package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
)

type legacyCursor struct {
	Libretto uint64 `json:"libretto"`
	Source   uint64 `json:"source"`
}

func legacyCursorsPath(root, source string) string {
	return filepath.Join(root, "_studiers", strings.TrimPrefix(source, "@")+".cursors.json")
}

func (s *XwalStore) legacySource(fid string, v uint64) uint64 {
	pairs, ok := s.legacyCursors[strings.TrimPrefix(fid, "@")]
	if !ok {
		return v
	}
	i, found := slices.BinarySearchFunc(pairs, v, func(p legacyCursor, v uint64) int {
		switch {
		case p.Libretto < v:
			return -1
		case p.Libretto > v:
			return 1
		}
		return 0
	})
	if found {
		return pairs[i].Source
	}
	if i == 0 {
		return 0
	}
	return pairs[i-1].Source
}

type LibrettosOut struct {
	Folded int
	Husks  int
}

func (b *XwalBackend) foldLibrettosAtOpen() error {
	f, err := readSchema(b.root)
	if err != nil {
		return err
	}
	if !f.LibrettosOut {
		start := time.Now()
		var rep LibrettosOut
		if b.holdsLibrettos() {
			if err := b.materializeLegacyUI(); err != nil {
				return err
			}
			if rep, err = b.foldLibrettos(); err != nil {
				return err
			}
			if err := b.loadLegacyCursors(); err != nil {
				return err
			}
			b.ReconcileStudyIndex()
			if err := b.retainLegacyWindows(); err != nil {
				return err
			}
		}
		if f, err = readSchema(b.root); err != nil {
			return err
		}
		f.LibrettosOut = true
		if err := writeSchema(b.root, f); err != nil {
			return err
		}
		slog.Info("librettos folded into their forms", "root", b.root, "folded", rep.Folded,
			"husks", rep.Husks, "ms", time.Since(start).Milliseconds())
	}
	return b.loadLegacyCursors()
}

func (b *XwalBackend) foldLibrettos() (LibrettosOut, error) {
	var rep LibrettosOut
	for _, st := range b.store.trunks.Stumps() {
		source, ok := legacyLibrettoSource(st.Name)
		if !ok {
			continue
		}
		if _, live := b.liveSource(source); !live {
			if err := b.markLegacyDead(st.Name); err != nil {
				return rep, err
			}
			rep.Husks++
			continue
		}
		path := legacyCursorsPath(b.root, source)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			pairs, err := b.librettoCursors(st.Name)
			if err != nil {
				return rep, err
			}
			if err := writeJSONSynced(path, pairs); err != nil {
				return rep, err
			}
		} else if err != nil {
			return rep, err
		}
		if err := b.store.CollectStump(st.Name); err != nil {
			return rep, err
		}
		rep.Folded++
	}
	return rep, nil
}

func (b *XwalBackend) liveSource(bare string) (string, bool) {
	for _, id := range []string{bare, "@" + bare} {
		if _, ok := b.store.trunks.Kind(id); ok {
			return id, true
		}
	}
	return "", false
}

func (b *XwalBackend) librettoCursors(stump string) ([]legacyCursor, error) {
	log := &stumpFormLog{store: b.store, stump: stump}
	var pairs []legacyCursor
	last := uint64(0)
	err := log.RangePatches(1, 0, func(index uint64, payload []byte) error {
		var rec formRecord
		if err := json.Unmarshal(payload, &rec); err != nil {
			return err
		}
		if e, ok := rec.Patch.Entry(legacyLibrettoAtKey); ok && !e.IsRemoval() {
			var at uint64
			if json.Unmarshal(e.New, &at) == nil {
				last = at
			}
		}
		pairs = append(pairs, legacyCursor{Libretto: index, Source: last})
		return nil
	})
	return pairs, err
}

const (
	legacyLibrettoAtKey   = "system.libretto.at"
	legacyLibrettoRefsKey = "system.libretto.refs"
)

func (b *XwalBackend) legacyHusk(source string) (*Form, bool) {
	stump := legacyLibrettoPrefix + strings.TrimPrefix(source, "@")
	if !b.store.trunks.IsStump(stump) {
		return nil, false
	}
	b.modelsMu.Lock()
	defer b.modelsMu.Unlock()
	if f := b.legacy[stump]; f != nil {
		return f, true
	}
	f, err := OpenForm(&stumpFormLog{store: b.store, stump: stump})
	if err != nil {
		slog.Warn("legacy libretto unreadable", "form", source, "err", err)
		return nil, false
	}
	if b.legacy == nil {
		b.legacy = map[string]*Form{}
	}
	b.legacy[stump] = f
	return f, true
}

func (b *XwalBackend) collectLegacyHusks() int {
	n := 0
	for _, st := range b.store.trunks.Stumps() {
		source, ok := legacyLibrettoSource(st.Name)
		if !ok {
			continue
		}
		if b.studied(source) {
			continue
		}
		b.modelsMu.Lock()
		if f := b.legacy[st.Name]; f != nil {
			f.Close()
			delete(b.legacy, st.Name)
		}
		b.modelsMu.Unlock()
		if err := b.store.CollectStump(st.Name); err != nil {
			slog.Warn("legacy libretto: not collected", "stump", st.Name, "err", err)
			continue
		}
		n++
	}
	return n
}

func (b *XwalBackend) loadLegacyCursors() error {
	ents, err := os.ReadDir(filepath.Join(b.root, "_studiers"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		source, ok := strings.CutSuffix(e.Name(), ".cursors.json")
		if !ok {
			continue
		}
		pairs, err := readJSON[[]legacyCursor](filepath.Join(b.root, "_studiers", e.Name()))
		if err != nil {
			return err
		}
		if pairs == nil {
			return fmt.Errorf("legacy cursors for %s are missing", source)
		}
		if b.store.legacyCursors == nil {
			b.store.legacyCursors = map[string][]legacyCursor{}
		}
		b.store.legacyCursors[source] = *pairs
	}
	return nil
}

func (b *XwalBackend) markLegacyDead(stump string) error {
	f, err := OpenForm(&stumpFormLog{store: b.store, stump: stump})
	if err != nil {
		return err
	}
	defer f.Close()
	if raw, ok := f.Read().Snapshot.Get(form.KeyLibrettoAlive); ok && string(raw) == "false" {
		return nil
	}
	_, _, err = f.ApplyEffectPrivileged(form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KeyLibrettoAlive: json.RawMessage("false")}, nil), 0)
	return err
}

func (b *XwalBackend) retainLegacyWindows() error {
	for _, n := range b.store.Conversations() {
		log, err := b.OpenFigIR(n.ID)
		if err != nil {
			return err
		}
		declared, err := b.studiesOfBoundForm(n.ID)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, e := range log.Read() {
			for source, at := range e.StudyVersions {
				if seen[source] {
					continue
				}
				seen[source] = true
				if _, err := b.retainStudy(source, n.ID, at); err != nil {
					return err
				}
				if !slices.Contains(declared, source) {
					if err := b.dropStudy(source, n.ID); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (b *XwalBackend) holdsLibrettos() bool {
	for _, st := range b.store.trunks.Stumps() {
		if _, ok := legacyLibrettoSource(st.Name); ok {
			return true
		}
	}
	return false
}
