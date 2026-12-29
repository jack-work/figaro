package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/form"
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
	h, err := readLegacyHistory(log)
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

func TestHistoriesOverTheLimitLetGoOfTheOldest(t *testing.T) {
	s := newLegacyStudier(t)
	other, _, err := s.b.CreateForm("", setPatch(map[string]string{"brief": "c"}))
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyLibretto(t, s.b, other)
	l := newLegacyHistories(s.b.store)
	l.max = 1
	for _, source := range []string{s.source, other, s.source} {
		if h, ok := l.of(source); !ok || h.head == 0 {
			t.Fatalf("%s was not read", source)
		}
		if len(l.held) != 1 {
			t.Errorf("%d histories are held over the limit, want the last alone", len(l.held))
		}
	}
}
