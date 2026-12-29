package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"runtime/debug"
	"sort"
	"strings"
	"sync"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/progress"
)

const legacyStateEvery = 64

const legacyHistoriesHeld = 512 << 20

func legacyHistoriesBudget() int64 {
	if limit := debug.SetMemoryLimit(-1); limit < math.MaxInt64 {
		return max(legacyHistoriesHeld, limit/4)
	}
	return legacyHistoriesHeld
}

var errHistoryTooLarge = errors.New("the history is larger than the conversion holds")

type legacyHistory struct {
	head    uint64
	now     form.Snapshot
	patches []VersionedPatch
	states  []form.Snapshot
	bytes   int64
	letGo   bool
}

func readLegacyHistory(log FormLog, room int64) (*legacyHistory, error) {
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
		if h.bytes > room {
			return errHistoryTooLarge
		}
		return nil
	})
	if errors.Is(err, errHistoryTooLarge) {
		return h.withoutDetails(), nil
	}
	return h, err
}

func (h *legacyHistory) withoutDetails() *legacyHistory {
	return &legacyHistory{head: h.head, now: h.now, letGo: true}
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
	once sync.Once
	h    *legacyHistory
}

type legacyHistories struct {
	store *XwalStore
	max   int64

	mu    sync.Mutex
	held  map[string]*heldHistory
	bytes int64
	letGo int
}

func newLegacyHistories(store *XwalStore) *legacyHistories {
	return &legacyHistories{store: store, max: legacyHistoriesBudget(), held: map[string]*heldHistory{}}
}

func (l *legacyHistories) of(source string) (*legacyHistory, bool) {
	stump := legacyLibrettoPrefix + strings.TrimPrefix(source, "@")
	if !l.store.trunks.IsStump(stump) {
		return nil, false
	}
	l.mu.Lock()
	e := l.held[stump]
	if e == nil {
		e = &heldHistory{}
		l.held[stump] = e
	}
	l.mu.Unlock()
	e.once.Do(func() {
		h, err := readLegacyHistory(&stumpFormLog{store: l.store, stump: stump}, l.room())
		if err != nil {
			slog.Warn("legacy libretto unreadable", "form", source, "err", err)
			return
		}
		e.h = l.keep(h)
	})
	return e.h, e.h != nil
}

func (l *legacyHistories) room() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.max - l.bytes
}

func (l *legacyHistories) keep(h *legacyHistory) *legacyHistory {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h.letGo || l.bytes+h.bytes > l.max {
		l.letGo++
		return h.withoutDetails()
	}
	l.bytes += h.bytes
	return h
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
