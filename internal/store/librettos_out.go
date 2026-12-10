package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/progress"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

type legacyCursor struct {
	Libretto uint64 `json:"libretto"`
	Source   uint64 `json:"source"`
}

func legacyCursorsPath(root, source string) string {
	return filepath.Join(root, "_librettos", strings.TrimPrefix(source, "@")+".json")
}

func (s *XwalStore) legacySource(fid string, v uint64) (uint64, bool) {
	bare := strings.TrimPrefix(fid, "@")
	pairs, ok := s.legacyCursors[bare]
	if !ok {
		return v, s.legacyNumbered[bare]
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
		return pairs[i].Source, true
	}
	if i == 0 {
		return 0, false
	}
	return pairs[i-1].Source, true
}

type LibrettosOut struct {
	Folded        int
	Husks         int
	Materialized  int
	Swept         int
	StampsDropped int
}

func (b *XwalBackend) foldLibrettosAtOpen() error {
	f, err := readSchema(b.root)
	if err != nil {
		return err
	}
	if !f.LibrettosOut {
		start := time.Now()
		var rep LibrettosOut
		resumed := b.foldDone(foldStartedMark)
		if resumed || b.holdsLibrettos() || b.holdsLegacyStamps() {
			if err := b.markFoldDone(foldStartedMark); err != nil {
				return err
			}
			if rep, err = b.materializeLegacyUI(); err != nil {
				return err
			}
			folded, err := b.foldLibrettos()
			if err != nil {
				return err
			}
			rep.Folded, rep.Husks = folded.Folded, folded.Husks
			if err := b.loadLegacyCursors(); err != nil {
				return err
			}
			stamps := map[string]studyStampsRead{}
			b.reconcileStudyIndex(stamps)
			b.foldReached("reconciled")
			if err := b.retainLegacyWindows(stamps); err != nil {
				return err
			}
		}
		if f, err = readSchema(b.root); err != nil {
			return err
		}
		f.LibrettosOut = true
		if f.StoreVersion < foldedGeneration {
			f.StoreVersion = foldedGeneration
			f.Downgrade = DowngradeCommand(b.liveRoot())
		}
		if err := writeSchema(b.root, f); err != nil {
			return err
		}
		b.foldReached("recorded")
		b.lastFold = rep
		slog.Info("librettos folded into their forms", "root", b.root, "resumed", resumed, "folded", rep.Folded,
			"husks", rep.Husks, "studies_materialized", rep.Materialized, "studies_swept", rep.Swept,
			"stamps_dropped", rep.StampsDropped, "ms", time.Since(start).Milliseconds())
	}
	if f.StoreVersion < foldedGeneration {
		if err := stampGenerationAt(b.root, foldedGeneration, b.liveRoot()); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(b.foldMarks()); err != nil {
		slog.Warn("libretto fold: its resume marks were not removed", "err", err)
	}
	return b.loadLegacyCursors()
}

const foldedGeneration = 4

const OldestImportableGeneration = foldedGeneration

const foldStartedMark = "started"

func (b *XwalBackend) foldMarks() string { return filepath.Join(b.root, "_librettos", "fold") }

func (b *XwalBackend) foldDone(mark string) bool {
	_, err := os.Stat(filepath.Join(b.foldMarks(), mark))
	return err == nil
}

func (b *XwalBackend) markFoldDone(mark string) error {
	if b.foldDone(mark) {
		return nil
	}
	if err := writeJSONSynced(filepath.Join(b.foldMarks(), mark), true); err != nil {
		return err
	}
	b.foldReached(strings.SplitN(mark, "/", 2)[0])
	return nil
}

func (b *XwalBackend) foldReached(point string) {
	if b.foldAt != nil {
		b.foldAt(point)
	}
}

func (b *XwalBackend) LastLibrettoFold() LibrettosOut { return b.lastFold }

func (b *XwalBackend) foldLibrettos() (LibrettosOut, error) {
	var rep LibrettosOut
	for _, st := range b.store.trunks.Stumps() {
		source, ok := legacyLibrettoSource(st.Name)
		if !ok {
			continue
		}
		progress.Bump(1)
		if _, live := b.liveSource(source); !live {
			if err := b.markLegacyDead(st.Name); err != nil {
				return rep, err
			}
			b.foldReached("husk")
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
			b.foldReached("cursors")
		} else if err != nil {
			return rep, err
		}
		if err := b.store.CollectStump(st.Name); err != nil {
			return rep, err
		}
		b.foldReached("collected")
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
		progress.Bump(1)
		var rec formRecord
		if err := json.Unmarshal(payload, &rec); err != nil {
			return fmt.Errorf("libretto %s record %d: %w", stump, index, err)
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

func (b *XwalBackend) collectLegacyHusks(owed func(string) bool) int {
	n := 0
	for _, st := range b.store.trunks.Stumps() {
		source, ok := legacyLibrettoSource(st.Name)
		if !ok {
			continue
		}
		if owed(source) {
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
	numbered := map[string]bool{}
	for _, st := range b.store.trunks.Stumps() {
		if source, ok := legacyLibrettoSource(st.Name); ok {
			numbered[source] = true
		}
	}
	b.store.legacyNumbered = numbered
	ents, err := os.ReadDir(filepath.Join(b.root, "_librettos"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		source, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		progress.Bump(1)
		pairs, err := readJSON[[]legacyCursor](filepath.Join(b.root, "_librettos", e.Name()))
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
		return fmt.Errorf("libretto %s: %w", stump, err)
	}
	defer f.Close()
	if raw, ok := f.Read().Snapshot.Get(form.KeyLibrettoAlive); ok && string(raw) == "false" {
		return nil
	}
	_, _, err = f.ApplyEffectPrivileged(form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KeyLibrettoAlive: json.RawMessage("false")}, nil), 0)
	return err
}

func (b *XwalBackend) retainLegacyWindows(stamps map[string]studyStampsRead) error {
	var ids []string
	for _, n := range b.store.Conversations() {
		if !b.foldDone("retained/" + n.ID) {
			ids = append(ids, n.ID)
		}
	}
	_, err := foldEach(ids, foldWorkers(), func(id string) (LibrettosOut, error) {
		return LibrettosOut{}, b.retainLegacyWindow(id, stamps)
	})
	return err
}

func (b *XwalBackend) retainLegacyWindow(id string, stamps map[string]studyStampsRead) error {
	if err := b.refuseUnreadableChannel(id, chanIR); err != nil {
		return err
	}
	declared, err := b.studiesOfBoundForm(id)
	if err != nil {
		return err
	}
	read, ok := stamps[id]
	if !ok {
		read = b.readStudyStamps(id)
	}
	for _, s := range read.seen {
		if _, err := b.retainStudy(s.source, id, s.at); err != nil {
			return err
		}
		if !slices.Contains(declared, s.source) {
			if err := b.dropStudy(s.source, id); err != nil {
				return err
			}
		}
	}
	return b.markFoldDone("retained/" + id)
}

func (b *XwalBackend) holdsLibrettos() bool {
	for _, st := range b.store.trunks.Stumps() {
		if _, ok := legacyLibrettoSource(st.Name); ok {
			return true
		}
	}
	return false
}

func (b *XwalBackend) holdsLegacyStamps() bool {
	for _, t := range b.store.trunks.ListLight() {
		if t.Kind != string(kindConversation) {
			continue
		}
		found := false
		_ = b.rawIR(t.ID, func(_ uint64, _ message.Role, cursors map[string]uint64) bool {
			for k := range cursors {
				if strings.HasPrefix(k, legacyCursorPrefix) {
					found = true
					return false
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func (b *XwalBackend) rawIR(id string, visit func(lt uint64, role message.Role, cursors map[string]uint64) bool) error {
	x, err := b.store.openNode(id)
	if err != nil {
		return err
	}
	defer x.Close()
	first, last, _ := x.ChannelBounds(chanIR)
	first = max(first, 1)
	for lt := first; lt <= last; lt++ {
		progress.Bump(1)
		r, err := x.ReadAt(chanIR, lt)
		if err != nil {
			continue
		}
		if !visit(lt, leadingRole(r.Payload), r.Cursors) {
			return nil
		}
	}
	return nil
}

func leadingRole(payload []byte) message.Role {
	if raw, ok := topLevelValue(payload, "role"); ok {
		var role message.Role
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &role)
		}
		return role
	}
	var m struct {
		Role message.Role `json:"role"`
	}
	_ = json.Unmarshal(payload, &m)
	return m.Role
}

func topLevelValue(obj []byte, want string) ([]byte, bool) {
	if len(obj) < 2 || obj[0] != '{' {
		return nil, false
	}
	i := 1
	for i < len(obj) && obj[i] == '"' {
		keyEnd := bytes.IndexByte(obj[i+1:], '"')
		if keyEnd < 0 {
			return nil, false
		}
		key := obj[i+1 : i+1+keyEnd]
		at := i + 1 + keyEnd + 1
		if bytes.IndexByte(key, '\\') >= 0 || at >= len(obj) || obj[at] != ':' {
			return nil, false
		}
		end, ok := xwal.JSONValueEnd(obj, at+1)
		if !ok {
			return nil, false
		}
		if string(key) == want {
			return obj[at+1 : end], true
		}
		if end == len(obj)-1 && obj[end] == '}' {
			return nil, true
		}
		if end >= len(obj) || obj[end] != ',' {
			return nil, false
		}
		i = end + 1
	}
	return nil, false
}
