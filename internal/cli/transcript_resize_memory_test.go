package cli

import (
	"runtime"
	"testing"
)

func TestWidthRowCacheOverheadIsReportedAndBounded(t *testing.T) {
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	tr := resizeBenchTranscript(60, 2)
	base := heap()
	var perWidth []uint64
	for i, w := range []int{90, 80, 70, 60, 50} {
		tr.resize(w, 40)
		tr.completeRows()
		perWidth = append(perWidth, heap()-base)
		t.Logf("after width %d (%d widths visited): +%d KB heap, %d other widths kept", w, i+1, (heap()-base)/1024, len(tr.stashedWidths()))
	}
	if got := len(tr.stashedWidths()); got != otherWidthsKept {
		t.Fatalf("%d other widths kept, want the cap %d", got, otherWidthsKept)
	}
	last, prev := perWidth[len(perWidth)-1], perWidth[len(perWidth)-2]
	if last > prev+prev/2+256<<10 {
		t.Fatalf("heap kept growing past the cap: %d -> %d bytes", prev, last)
	}
	runtime.KeepAlive(tr)
}
