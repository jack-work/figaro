package store

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/segment"
)

type listedPatches struct {
	FormLog
	patches []form.Patch
}

func (l listedPatches) RangePatches(from, upTo uint64, fn func(uint64, []byte) error) error {
	for i, p := range l.patches {
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if err := fn(uint64(i+1), raw); err != nil {
			return err
		}
	}
	return nil
}

// The conversion reads a libretto once and answers every version from that:
// each answer is the one a replay from the first record gives, but for the
// libretto's own bookkeeping.
func TestALegacyHistoryAnswersEveryVersionAsAReplayDoes(t *testing.T) {
	var log listedPatches
	snap := form.Snapshot{}
	var replayed []form.Snapshot
	for i := range 3*legacyStateEvery + 5 {
		set := map[string]json.RawMessage{legacyLibrettoRefsKey: json.RawMessage(fmt.Sprintf(`["%d"]`, i))}
		var del []string
		if i%3 != 0 {
			set[fmt.Sprintf("queue.e%d.state", i%7)] = json.RawMessage(fmt.Sprint(i))
		}
		if i%11 == 10 {
			del = []string{fmt.Sprintf("queue.e%d", (i+1)%7)}
		}
		p := form.Build(snap, set, del)
		snap = snap.Apply(p)
		log.patches, replayed = append(log.patches, p), append(replayed, snap.DeletePath(legacyLibrettoRefsKey))
	}
	h, err := readLegacyHistory(log, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range replayed {
		got, err := h.stateAt(uint64(i + 1))
		if err != nil || !got.Diff(want).IsIdentity() {
			t.Fatalf("version %d: %v, differs by %v", i+1, err, got.Diff(want))
		}
	}
	if _, err := h.stateAt(h.head + 1); err == nil {
		t.Error("a version past the end was answered")
	}
}

// A history that does not fit is read once and told without details: reading
// it again for every figaro took hours on a store of large forms.
func TestAHistoryOverTheLimitIsReadOnceAndToldWithoutDetails(t *testing.T) {
	s := newLegacyStudier(t)
	l := newLegacyHistories(s.b.store)
	l.max = 1
	first, ok := l.of(s.source)
	if !ok || !first.letGo || len(first.patches) != 0 {
		t.Fatalf("history over the limit: read %v, %+v", ok, first)
	}
	if again, _ := l.of(s.source); again != first || l.letGo != 1 {
		t.Fatal("it was read again")
	}
	s.b.histories = l
	s.stamp(t, 1)
	if _, err := s.b.materializeLegacyAria(s.aria); err != nil {
		t.Fatal(err)
	}
	if rows := s.rows(t); len(rows) != 1 || !s.resynced(rows[0]) {
		t.Fatalf("rows %+v, want one that says it changed", rows)
	}
}

// The daemon trims the cache of file payloads on a timer that starts behind
// the open. An open that converts a store reads all of it, so it trims itself.
func TestAnOpenTrimsTheFilePayloadsItRead(t *testing.T) {
	budget := segment.CacheBudget()
	segment.SetCacheBudget(1)
	defer segment.SetCacheBudget(budget)
	s := newLegacyStudier(t)
	stop := trimSegmentCacheWhileOpening()
	defer stop()
	if err := s.b.rawIR(s.aria, func(uint64, message.Role, string, map[string]uint64) bool { return true }); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); segment.CachedBytes() > 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d bytes are still cached", segment.CachedBytes())
		}
	}
}
