package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/xwal"
)

type Outbound struct {
	*xwal.Export
	Metas map[string]json.RawMessage
}

func (b *XwalBackend) Component(id string) (xwal.Component, error) {
	return b.store.trunks.Component(id)
}

func (b *XwalBackend) ExportComponent(id, token string) (*Outbound, error) {
	e, err := b.store.trunks.Export(id, token)
	if err != nil {
		return nil, err
	}
	out := &Outbound{Export: e, Metas: map[string]json.RawMessage{}}
	for _, trunk := range e.TrunkIDs() {
		raw, err := os.ReadFile(b.metaPath(trunk))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			e.Close()
			return nil, err
		}
		out.Metas[trunk] = raw
	}
	return out, nil
}

func (b *XwalBackend) BeginImport(token string, c xwal.Component) (*xwal.Graft, error) {
	return b.store.trunks.BeginGraft(token, c)
}

func (b *XwalBackend) OpenImport(token string) (*xwal.Graft, error) {
	return b.store.trunks.OpenGraft(token)
}

func (b *XwalBackend) PendingImports() []string { return b.store.trunks.PendingGrafts() }

func (b *XwalBackend) CommitImport(g *xwal.Graft, digest string, metas map[string]json.RawMessage) error {
	members := map[string]bool{}
	for _, id := range g.Component().TrunkIDs() {
		members[id] = true
	}
	decoded := make(map[string]*AriaMeta, len(metas))
	for id, raw := range metas {
		if !members[id] {
			return fmt.Errorf("store: meta for %s, which is not in this move", id)
		}
		var m AriaMeta
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("store: meta for %s: %w", id, err)
		}
		decoded[id] = &m
	}
	if err := g.Admitted(); err != nil {
		return err
	}
	for id, m := range decoded {
		lives, err := b.store.trunks.Holds(id)
		if err != nil {
			return err
		}
		if lives {
			mine, err := b.Meta(id)
			if err != nil {
				return err
			}
			if mine != nil {
				decoded[id] = mine
				continue
			}
		}
		c := b.metaCache(id)
		c.mu.Lock()
		err = b.writeMetaRawLocked(id, c, m)
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	arriving := slices.Collect(maps.Keys(members))
	b.doubtStudiersOf(arriving...)
	for _, id := range arriving {
		if _, here := b.store.trunks.Kind(id); !here {
			b.dropHandle(id)
			b.forgetReadable(id)
			b.dropForm(id)
		}
		b.atRemoveStage(id, "arriving")
	}
	if err := g.Commit(digest); err != nil {
		return errors.Join(err, b.forgetMetaOfAbsent(g.Component().TrunkIDs()))
	}
	b.doubtStudiersOf(arriving...)
	for id := range members {
		b.unbury(id)
	}
	for id, m := range decoded {
		if m.TombstonedAtMS > 0 {
			b.store.trunks.BarUntilUnlinked([]string{id})
		}
		b.ttlNoted(id, m)
		if kind, ok := b.store.trunks.Kind(id); ok && kind == string(kindForm) {
			b.roleFromState(id)
		}
	}
	for id := range members {
		if !b.Buried(id) {
			b.retainDeclared(id)
		}
	}
	return nil
}

func (b *XwalBackend) unbury(id string) {
	b.ttlMu.Lock()
	delete(b.buried, id)
	b.ttlMu.Unlock()
}

func (b *XwalBackend) retainDeclared(studier string) {
	declared, err := b.studiesOfBoundForm(studier)
	if err != nil {
		b.doubtAllStudiers()
		slog.Warn("a studier's studies cannot be read and are not indexed", "aria", studier, "err", err)
		return
	}
	for _, source := range declared {
		if _, here := b.store.trunks.Kind(source); !here || b.Buried(source) {
			continue
		}
		if _, err := b.retainStudy(source, studier, b.studyStart(studier, source)); err != nil {
			slog.Warn("move: a returning studier's study not indexed; the next sweep indexes it",
				"aria", studier, "form", source, "err", err)
		}
	}
}

func (b *XwalBackend) AbortImport(g *xwal.Graft) error {
	if err := g.Abort(); err != nil {
		return err
	}
	return b.forgetMetaOfAbsent(g.Component().TrunkIDs())
}

func (b *XwalBackend) forgetMetaOfAbsent(ids []string) error {
	for _, id := range ids {
		lives, err := b.store.trunks.Holds(id)
		if err != nil {
			return err
		}
		if !lives {
			b.forgetMeta(id)
		}
	}
	return nil
}

func (b *XwalBackend) forgetMeta(id string) {
	b.mu.Lock()
	delete(b.metas, id)
	b.mu.Unlock()
	_ = os.Remove(b.metaPath(id))
}

var ErrIsMoving = errors.New("is moving; try again when the move settles")

var ErrStudiersChanged = errors.New("move: a studier came after the tells; it is told at the next settle")

func (b *XwalBackend) RemoveMoved(c xwal.Component, token string, told map[string][]string) error {
	ids := c.TrunkIDs()
	stump := ""
	if len(ids) > 0 {
		stump = b.store.topologySnapshot().byID[ids[0]].Stump
	}
	b.store.deleting.Lock()
	defer b.store.deleting.Unlock()
	if err := b.store.trunks.EveryMarkerRead(); err != nil {
		return err
	}
	b.shiftGoing(ids, 1)
	defer b.shiftGoing(ids, -1)
	defer b.store.trunks.BarBirths(ids)()
	if err := b.store.trunks.ComponentStands(c); err != nil {
		return err
	}
	for _, id := range ids {
		if err := b.sealMoved(id, told[id]); err != nil {
			return fmt.Errorf("move %s: %w", id, err)
		}
	}
	for _, id := range ids {
		b.atRemoveStage(id, "moving")
	}
	b.buryAs(movedAway, ids, false)
	for _, id := range ids {
		b.atRemoveStage(id, "buried")
	}
	b.store.mu.Lock()
	_, err := b.store.trunks.RemoveComponent(c, token)
	b.store.mu.Unlock()
	if err != nil {
		return err
	}
	b.unlinked(ids)
	b.store.collectStumpAfterDelete(stump)
	return nil
}

func (b *XwalBackend) Moves() *Moves { return b.moves }

func (b *XwalBackend) HoldGoing(ids []string) (release func()) {
	b.shiftGoing(ids, 1)
	return func() { b.shiftGoing(ids, -1) }
}

func (b *XwalBackend) StudiersOf(id string) []string {
	return b.StudiersOfEach([]string{id})[id]
}

func (b *XwalBackend) StudiersOfEach(ids []string) map[string][]string {
	out := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return out
	}
	declared, _ := b.studiersBySource()
	for _, id := range ids {
		var of []string
		if present, err := b.headPresentOf(id); err == nil {
			if ix, err := studierEntries(present); err == nil {
				for s := range ix.Studiers {
					of = append(of, sourceID(b, s))
				}
			}
		}
		for _, s := range declared[strings.TrimPrefix(id, "@")] {
			if !slices.Contains(of, s) {
				of = append(of, s)
			}
		}
		slices.Sort(of)
		out[id] = of
	}
	return out
}

func (b *XwalBackend) MarkMovedAway(id, dest string) (uint64, error) {
	snap, err := b.FormState(id)
	if err != nil {
		return 0, err
	}
	if raw, ok := snap.Get(form.KeyLibrettoAlive); ok && string(raw) == "false" {
		return b.FormVersion(id)
	}
	to, err := json.Marshal(dest)
	if err != nil {
		return 0, err
	}
	return b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.KeyLibrettoAlive: json.RawMessage("false"),
		form.KeyMovedTo:       to,
	}, nil))
}

func (b *XwalBackend) ObserveForAppend(aria, formID string) (undo func()) {
	if !b.store.observeAlso(aria, formID) {
		return func() {}
	}
	return func() { b.store.forgetObserved(aria, formID) }
}

func (b *XwalBackend) EndStudy(aria, formID string) error {
	left, err := b.SourceLeft(formID)
	if err != nil {
		return fmt.Errorf("%s cannot be read: its study is not ended: %w", formID, err)
	}
	if !left {
		return fmt.Errorf("%s is here and alive: its study is not ended", formID)
	}
	return b.endStudy(aria, formID)
}

func (b *XwalBackend) SourceLeft(id string) (bool, error) {
	if _, here := b.store.trunks.Kind(id); !here {
		return true, nil
	}
	snap, err := b.FormState(id)
	if err != nil {
		return false, err
	}
	raw, ok := snap.Get(form.KeyLibrettoAlive)
	return ok && string(raw) == "false", nil
}

func (b *XwalBackend) sealMoved(id string, told []string) error {
	if !huskKind(b.store.trunks.Kind(id)) {
		return nil
	}
	_, err := b.sealing(id, func(f *Form) (bool, error) { return f.seal(movedAway, 0, keptByNoneUntold(told)) })
	return err
}

func keptByNoneUntold(told []string) func(patched, present form.Snapshot) (bool, error) {
	tellers := make(map[string]bool, len(told))
	for _, s := range told {
		tellers[strings.TrimPrefix(s, "@")] = true
	}
	return func(_, present form.Snapshot) (bool, error) {
		ix, err := studierEntries(present)
		if err != nil {
			return false, err
		}
		for s := range ix.Studiers {
			if !tellers[s] {
				return false, fmt.Errorf("%w: %s", ErrStudiersChanged, s)
			}
		}
		return false, nil
	}
}
