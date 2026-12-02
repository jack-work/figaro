package cli

import (
	"sync"
	"testing"
	"time"
)

func TestAResizeStormOfSixtyWidthsRendersOnceAfterTheLastEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("a three second storm; skipped under -short")
	}
	direct := resizeBenchTranscript(20, 12)
	start := time.Now()
	for i := range 10 {
		direct.resize(61+i, 40)
		direct.completeRows()
	}
	everyEvent := time.Since(start) * 6

	tr := resizeBenchTranscript(20, 12)
	var mu sync.Mutex
	var applies int
	var settled time.Duration
	done := make(chan struct{})
	var lastEvent time.Time
	d := newResizeDebounce(resizeQuiet, 0, func(w, h int) {
		mu.Lock()
		defer mu.Unlock()
		applies++
		begin := time.Now()
		tr.resize(w, h)
		settled = time.Since(begin)
		tr.completeRows()
		if applies == 1 {
			close(done)
		}
	})
	defer d.Stop()
	for i := range 60 {
		lastEvent = time.Now()
		d.Event(61+i, 40)
		time.Sleep(50 * time.Millisecond)
	}
	<-done
	toSettled := time.Since(lastEvent)
	time.Sleep(3 * resizeQuiet)
	mu.Lock()
	defer mu.Unlock()
	if applies != 1 {
		t.Fatalf("%d renders for one storm, want 1", applies)
	}
	if tr.w != 120 {
		t.Fatalf("settled at width %d, want the last event's 120", tr.w)
	}
	t.Logf("render time over the storm: every event (measured over 10, scaled to 60) %v, debounced %v; last event to the settled apply %v (first frame %v)", everyEvent, settled, toSettled, settled)
}
