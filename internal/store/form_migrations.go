package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jack-work/figaro/api/form"
)

type FormMigration struct {
	Name      string
	Kinds     []string
	Transform form.FormTransform
}

var formMigrations = []FormMigration{
	{Name: "grants-moved", Kinds: []string{"", string(KindConversation), string(KindForm)}, Transform: moveListedGrants},
	{Name: "studies-keyed", Kinds: []string{"", string(KindConversation)}, Transform: form.StudiesKeyed},
}

const quotaMirrorName = "quota-mirror"

func moveListedGrants(s form.Snapshot) (form.Patch, string) {
	p, conflict := form.MoveListedGrants(s)
	if conflict {
		return p, "a list at " + form.GrantsKey + " beside " + form.ScopesKey + " is left in place: the figaro's scopes fail closed until the owner unsets " + form.GrantsKey
	}
	return p, ""
}

func (f schemaFile) applied(name string) bool {
	switch {
	case slices.Contains(f.Applied, name):
		return true
	case name == "grants-moved":
		return f.GrantsMoved
	case name == quotaMirrorName:
		return f.QuotaMirror
	}
	return false
}

func (f *schemaFile) markApplied(names ...string) {
	for _, legacy := range []string{"grants-moved", quotaMirrorName} {
		if f.applied(legacy) && !slices.Contains(f.Applied, legacy) {
			f.Applied = append(f.Applied, legacy)
		}
	}
	for _, n := range names {
		if !slices.Contains(f.Applied, n) {
			f.Applied = append(f.Applied, n)
		}
	}
	f.GrantsMoved, f.QuotaMirror = false, false
}

func pendingFormMigrations(f schemaFile) []FormMigration {
	var out []FormMigration
	for _, m := range formMigrations {
		if !f.applied(m.Name) {
			out = append(out, m)
		}
	}
	return out
}

type formMigrated struct {
	changed bool
	version uint64
	notes   []string
}

func (b *XwalBackend) runFormMigrationsAtOpen() error {
	f, err := readSchema(b.root)
	if err != nil {
		return err
	}
	pending := pendingFormMigrations(f)
	if len(pending) == 0 {
		return nil
	}
	start := time.Now()
	var ids []string
	var kinds []string
	for _, t := range b.store.trunks.ListLight() {
		for _, m := range pending {
			if slices.Contains(m.Kinds, t.Kind) {
				ids, kinds = append(ids, t.ID), append(kinds, t.Kind)
				break
			}
		}
	}
	results := make([]formMigrated, len(ids))
	index := make(map[string]int, len(ids))
	for i, id := range ids {
		index[id] = i
	}
	changed, err := eachForm(ids, func(id string) (bool, error) {
		i := index[id]
		r, err := b.migrateOneForm(id, kinds[i], pending)
		results[i] = r
		return r.changed, err
	})
	if err != nil {
		return fmt.Errorf("store %s: form migrations: %w", b.root, err)
	}
	for i, r := range results {
		for _, n := range r.notes {
			slog.Warn("form migration left a form as it was", "node", ids[i], "note", n)
		}
	}
	written := map[string]uint64{}
	for i, r := range results {
		if r.changed {
			written[ids[i]] = r.version
		}
	}
	if err := b.recordMigrated(written); err != nil {
		return err
	}
	if f, err = readSchema(b.root); err != nil {
		return err
	}
	names := make([]string, len(pending))
	for i, m := range pending {
		names[i] = m.Name
	}
	f.markApplied(names...)
	if err := writeSchema(b.root, f); err != nil {
		return err
	}
	slog.Info("form migrations applied", "root", b.root, "names", names, "forms", len(ids),
		"changed", changed, "ms", time.Since(start).Milliseconds())
	return nil
}

func migratedPath(root string) string { return filepath.Join(root, "form_migrated.json") }

func (b *XwalBackend) recordMigrated(written map[string]uint64) error {
	if len(written) == 0 {
		return nil
	}
	held := readMigrated(b.root)
	maps.Copy(held, written)
	return writeJSONSynced(migratedPath(b.root), held)
}

func (b *XwalBackend) loadMigrated() error {
	b.migratedAt = readMigrated(b.root)
	return nil
}

func readMigrated(root string) map[string]uint64 {
	held := map[string]uint64{}
	raw, err := os.ReadFile(migratedPath(root))
	if err == nil {
		err = json.Unmarshal(raw, &held)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("what the form migrations wrote is not known; studiers may be told of it", "root", root, "err", err)
		return map[string]uint64{}
	}
	return held
}

func (b *XwalBackend) migrateOneForm(id, kind string, pending []FormMigration) (formMigrated, error) {
	var ts []form.FormTransform
	var named []string
	for _, m := range pending {
		if slices.Contains(m.Kinds, kind) {
			ts, named = append(ts, m.Transform), append(named, m.Name)
		}
	}
	var r formMigrated
	f, release, err := b.openFormBriefly(id)
	if IsTheWholeStores(err) {
		return r, err
	}
	if err != nil {
		r.notes = append(r.notes, "unreadable: "+err.Error())
		return r, nil
	}
	defer release()
	snap, _ := f.Snapshot()
	p, note := form.Chain(ts...)(snap)
	if note != "" {
		r.notes = append(r.notes, fmt.Sprintf("%v: %s", named, note))
	}
	if p.IsIdentity() {
		return r, nil
	}
	version, _, err := f.applyRename(p)
	if errors.Is(err, ErrFormSealed) {
		r.notes = append(r.notes, "not written: "+err.Error())
		return r, nil
	} else if err != nil {
		return r, fmt.Errorf("%w: %w", errNotWritten, err)
	}
	r.changed, r.version = true, version
	return r, nil
}
