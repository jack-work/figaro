package cli

import (
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestAStormOfResizeEventsAppliesOnlyTheLastSizeOnce(t *testing.T) {
	var mu sync.Mutex
	var applied [][2]int
	done := make(chan struct{}, 4)
	d := newResizeDebounce(20*time.Millisecond, 0, func(w, h int) {
		mu.Lock()
		applied = append(applied, [2]int{w, h})
		mu.Unlock()
		done <- struct{}{}
	})
	defer d.Stop()
	for w := 60; w < 120; w++ {
		d.Event(w, 40)
	}
	<-done
	select {
	case <-done:
		t.Fatal("the storm applied more than once")
	case <-time.After(80 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	if len(applied) != 1 || applied[0] != [2]int{119, 40} {
		t.Fatalf("applied %v, want one apply at 119x40", applied)
	}
}

func TestAStoppedDebounceNeverApplies(t *testing.T) {
	applied := make(chan struct{}, 1)
	d := newResizeDebounce(10*time.Millisecond, 0, func(int, int) { applied <- struct{}{} })
	d.Event(80, 24)
	d.Stop()
	select {
	case <-applied:
		t.Fatal("a stopped debounce applied")
	case <-time.After(60 * time.Millisecond):
	}
}

func TestAWidthSeenAgainIsServedFromItsCachedRows(t *testing.T) {
	tr := resizeBenchTranscript(20, 2)
	first := reflect.ValueOf(tr.rowCache).Pointer()
	tr.resize(80, 40)
	tr.completeRows()
	if reflect.ValueOf(tr.rowCache).Pointer() == first {
		t.Fatal("a new width must start a new row set")
	}
	tr.resize(100, 40)
	if got := reflect.ValueOf(tr.rowCache).Pointer(); got != first {
		t.Fatal("returning to a width must reuse its cached rows, not render them again")
	}
	if tr.rowsPending() != 0 {
		t.Fatalf("%d rows pending after returning to a cached width", tr.rowsPending())
	}
}

func TestOnlyTheMostRecentOtherWidthsAreKept(t *testing.T) {
	tr := resizeBenchTranscript(20, 2)
	for _, w := range []int{90, 80, 70, 60, 50} {
		tr.resize(w, 40)
		tr.completeRows()
	}
	if got := tr.stashedWidths(); !reflect.DeepEqual(got, []int{60, 70}) {
		t.Fatalf("stashed widths %v, want the two most recent others [60 70]", got)
	}
}

func TestAnOtherWidthOlderThanTheAgeLimitIsDropped(t *testing.T) {
	tr := resizeBenchTranscript(20, 2)
	now := time.Unix(1_000_000, 0)
	tr.now = func() time.Time { return now }
	tr.resize(80, 40)
	tr.completeRows()
	now = now.Add(otherWidthsMaxAge + time.Second)
	tr.resize(70, 40)
	tr.completeRows()
	for _, w := range tr.stashedWidths() {
		if w == 100 {
			t.Fatalf("width 100 outlived the age limit: %v", tr.stashedWidths())
		}
	}
}

func TestAChangedMessageDropsEveryStashedWidth(t *testing.T) {
	tr := resizeBenchTranscript(20, 2)
	tr.resize(80, 40)
	tr.completeRows()
	if len(tr.stashedWidths()) == 0 {
		t.Fatal("fixture: no width was stashed")
	}
	tr.dropTurnsRows(map[int]struct{}{1: {}})
	if got := tr.stashedWidths(); len(got) != 0 {
		t.Fatalf("stale rows of a changed message survived at widths %v", got)
	}
}

func TestAResizeRendersOnlyAroundTheViewportAtOnce(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	if tr.rowsPending() == 0 {
		t.Fatal("every message was rendered before the resize returned")
	}
	at := tr.index.entryAt(tr.offset)
	if at < 0 || tr.index.entries[at].pending {
		t.Fatal("the message under the viewport must be rendered before the resize returns")
	}
}

func TestFillingTheRestMatchesRenderingEverythingAtOnce(t *testing.T) {
	lazy := resizeBenchTranscript(60, 12)
	anchor, within := lazy.viewportAnchor()
	lazy.resize(80, 40)
	lazy.completeRows()

	whole := resizeBenchTranscript(60, 12)
	whole.setSize(80, 40)
	whole.buildIndex()

	if lazy.index.total != whole.index.total {
		t.Fatalf("lines after filling: %d, rendered at once: %d", lazy.index.total, whole.index.total)
	}
	if !reflect.DeepEqual(lazy.lineKey, whole.lineKey) {
		t.Fatal("line keys differ between a filled and a whole render")
	}
	if key, _ := lazy.viewportAnchor(); key != anchor {
		t.Fatalf("the viewport moved off its slice: %v -> %v (within %d)", anchor, key, within)
	}
}

func TestFillingInSlicesFinishesAndLeavesNothingPending(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	first := tr.rowsPending()
	steps := 0
	for !tr.fillRows(time.Nanosecond) {
		steps++
		if steps > first+1 {
			t.Fatal("fillRows made no progress")
		}
	}
	if steps == 0 {
		t.Fatal("a one-nanosecond budget must leave work for a later slice")
	}
	if tr.lazy.on || tr.rowsPending() != 0 {
		t.Fatal("lazy state outlived the fill")
	}
}

func TestACachedWidthRowSetIsBoundedByTheKeptWidths(t *testing.T) {
	tr := resizeBenchTranscript(40, 2)
	_, live := tr.retained()
	for w := 90; w > 50; w-- {
		tr.resize(w, 40)
		tr.completeRows()
	}
	if got := len(tr.stashedWidths()); got > otherWidthsKept {
		t.Fatalf("%d other widths kept, limit %d", got, otherWidthsKept)
	}
	if tr.stashedRows() > otherWidthsKept*live*2 {
		t.Fatalf("stashed rows %d exceed the bound for %d kept widths of about %d rows", tr.stashedRows(), otherWidthsKept, live)
	}
}

func TestEveryResizeEventAndTheSettleThatFollowsAreMarked(t *testing.T) {
	type rec struct {
		name string
		kv   map[string]any
	}
	var mu sync.Mutex
	var got []rec
	prev := markResize
	markResize = func(name string, kv ...any) {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		mu.Lock()
		got = append(got, rec{name, m})
		mu.Unlock()
	}
	defer func() { markResize = prev }()
	applied := make(chan struct{}, 1)
	d := newResizeDebounce(15*time.Millisecond, 0, func(int, int) { applied <- struct{}{} })
	defer d.Stop()
	for w := 70; w < 75; w++ {
		d.Event(w, 30)
	}
	<-applied
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 6 {
		t.Fatalf("%d marks, want 5 events and 1 settle: %v", len(got), got)
	}
	for i := range 5 {
		if got[i].name != "resize.event" || got[i].kv["w"] != 70+i || got[i].kv["h"] != 30 {
			t.Fatalf("mark %d = %v", i, got[i])
		}
	}
	s := got[5]
	if s.name != "resize.settle" || s.kv["w"] != 74 || s.kv["events"] != 5 {
		t.Fatalf("settle mark = %v", s)
	}
	if ms, ok := s.kv["ms"].(float64); !ok || ms < 0 {
		t.Fatalf("settle ms = %v", s.kv["ms"])
	}
}
