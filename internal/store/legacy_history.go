package store

import (
	"container/list"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/progress"
)

const legacyStateEvery = 64

const legacyHistoriesHeld = 512 << 20

type legacyHistory struct {
	head    uint64
	now     form.Snapshot
	patches []VersionedPatch
	states  []form.Snapshot
	bytes   int64
}

func readLegacyHistory(log FormLog) (*legacyHistory, error) {
	h := &legacyHistory{}
	err := log.RangePatches(0, 0, func(index uint64, payload []byte) error {
		progress.Bump(1)
		var rec formRecord
		if err := json.Unmarshal(payload, &rec); err != nil {
			return err
		}
		h.head = index
		if rec.Patch.IsIdentity() {
			return nil
		}
		p := rec.Patch.Without(legacyBookkeeping)
		if len(p.Entries()) == 0 {
			return nil
		}
		if len(h.patches)%legacyStateEvery == 0 {
			h.states = append(h.states, h.now)
		}
		h.now = h.now.Apply(p)
		h.patches = append(h.patches, VersionedPatch{Version: index, Patch: p})
		h.bytes += int64(p.ApproxBytes())
		return nil
	})
	return h, err
}

func (h *legacyHistory) stateAt(version uint64) (form.Snapshot, error) {
	if version > h.head {
		return form.Snapshot{}, fmt.Errorf("form: version %d is past the head %d", version, h.head)
	}
	n := sort.Search(len(h.patches), func(i int) bool { return h.patches[i].Version > version })
	if n == len(h.patches) {
		return h.now, nil
	}
	from := n / legacyStateEvery
	snap := h.states[from]
	for _, vp := range h.patches[from*legacyStateEvery : n] {
		snap = snap.Apply(vp.Patch)
	}
	return snap, nil
}

func (h *legacyHistory) between(after, upTo uint64) []VersionedPatch {
	return patchRange(h.patches, after, upTo)
}

type heldHistory struct {
	source string
	once   sync.Once
	h      *legacyHistory
}

type legacyHistories struct {
	store *XwalStore
	max   int64

	mu     sync.Mutex
	recent *list.List
	held   map[string]*list.Element
	bytes  int64
}

func newLegacyHistories(store *XwalStore) *legacyHistories {
	return &legacyHistories{store: store, max: legacyHistoriesHeld, recent: list.New(), held: map[string]*list.Element{}}
}

func (l *legacyHistories) of(source string) (*legacyHistory, bool) {
	stump := legacyLibrettoPrefix + strings.TrimPrefix(source, "@")
	if !l.store.trunks.IsStump(stump) {
		return nil, false
	}
	l.mu.Lock()
	el := l.held[stump]
	if el == nil {
		el = l.recent.PushFront(&heldHistory{source: stump})
		l.held[stump] = el
	}
	l.recent.MoveToFront(el)
	e := el.Value.(*heldHistory)
	l.mu.Unlock()
	e.once.Do(func() {
		h, err := readLegacyHistory(&stumpFormLog{store: l.store, stump: stump})
		if err != nil {
			slog.Warn("legacy libretto unreadable", "form", source, "err", err)
			return
		}
		l.keep(e, h)
	})
	return e.h, e.h != nil
}

func (l *legacyHistories) keep(e *heldHistory, h *legacyHistory) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.h = h
	l.bytes += h.bytes
	for el := l.recent.Back(); l.bytes > l.max && el != nil && el != l.recent.Front(); {
		prev := el.Prev()
		if e := el.Value.(*heldHistory); e.h != nil {
			l.bytes -= e.h.bytes
			delete(l.held, e.source)
			l.recent.Remove(el)
		}
		el = prev
	}
}

func (b *XwalBackend) legacyHistory(source string) (*legacyHistory, bool) {
	b.modelsMu.Lock()
	if b.histories == nil {
		b.histories = newLegacyHistories(b.store)
	}
	l := b.histories
	b.modelsMu.Unlock()
	return l.of(source)
}

type boundStates struct {
	b    *XwalBackend
	id   string
	at   uint64
	snap form.Snapshot
	read bool
}

func (s *boundStates) stateAt(version uint64) (form.Snapshot, error) {
	if s.read && version == s.at {
		return s.snap, nil
	}
	f, err := s.b.visibleForm(s.id)
	if err != nil {
		return form.Snapshot{}, err
	}
	if s.read && version > s.at && version <= f.Read().Version {
		if ps, err := f.PatchesBetween(s.at, version); err == nil {
			for _, vp := range ps {
				s.snap = s.snap.Apply(vp.Patch)
			}
			s.at = version
			return s.snap, nil
		}
	}
	snap, err := f.StateAt(version)
	if err != nil {
		return form.Snapshot{}, err
	}
	s.at, s.snap, s.read = version, snap, true
	return snap, nil
}
