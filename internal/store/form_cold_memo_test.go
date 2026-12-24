package store_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/store"
)

// rangeLog records every log range a form decodes.
type rangeLog struct {
	*store.MemFormLog
	mu    sync.Mutex
	reads [][2]uint64
}

func (l *rangeLog) RangePatches(from, upTo uint64, fn func(uint64, []byte) error) error {
	l.mu.Lock()
	l.reads = append(l.reads, [2]uint64{from, upTo})
	l.mu.Unlock()
	return l.MemFormLog.RangePatches(from, upTo, fn)
}

func (l *rangeLog) take() [][2]uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.reads
	l.reads = nil
	return r
}

// coldForm writes n patches through a small resident window, so most of the
// history lies below it, and returns the form, its log and a second form over
// the same log whose reads are the reference.
func coldForm(t *testing.T, n int, value func(i int) string) (*store.Form, *rangeLog, *store.Form) {
	t.Helper()
	store.SetPatchWindow(64)
	t.Cleanup(func() { store.SetPatchWindow(2048) })
	mem := &store.MemFormLog{}
	w, err := store.OpenForm(mem)
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		require.NoError(t, apply(w, set(fmt.Sprintf("k%d", i%50), value(i))))
	}
	w.Close()
	log := &rangeLog{MemFormLog: mem}
	f, err := store.OpenForm(log)
	require.NoError(t, err)
	t.Cleanup(f.Close)
	ref, err := store.OpenForm(mem)
	require.NoError(t, err)
	t.Cleanup(ref.Close)
	log.take()
	return f, log, ref
}

func plainValue(i int) string { return fmt.Sprintf("%d", i) }

func versions(ps []store.VersionedPatch) []uint64 {
	out := make([]uint64, len(ps))
	for i, vp := range ps {
		out[i] = vp.Version
	}
	return out
}

func requireSameRead(t *testing.T, f, ref *store.Form, after, upTo uint64) []store.VersionedPatch {
	t.Helper()
	got, err := f.PatchesBetween(after, upTo)
	require.NoError(t, err)
	want, err := ref.PatchesBetween(after, upTo)
	require.NoError(t, err)
	require.Equal(t, versions(want), versions(got))
	for i := range want {
		require.Equal(t, want[i].Patch, got[i].Patch, "patch at version %d", want[i].Version)
	}
	return got
}

// A read inside the last cold read is served from memory and equals a log read.
func TestColdReadInsideTheLastOneDecodesNothing(t *testing.T) {
	f, log, ref := coldForm(t, 600, plainValue)
	requireSameRead(t, f, ref, 100, 300)
	require.Equal(t, [][2]uint64{{101, 300}}, log.take())

	requireSameRead(t, f, ref, 150, 250)
	requireSameRead(t, f, ref, 100, 300)
	assert.Empty(t, log.take(), "a contained read must not decode the log")
}

// A read from inside the last cold read to past its end decodes only the part
// past it: the turn opening that re-reads its window up to a later head.
func TestColdExtendingReadDecodesOnlyTheNewPart(t *testing.T) {
	f, log, ref := coldForm(t, 600, plainValue)
	requireSameRead(t, f, ref, 100, 300)
	log.take()

	requireSameRead(t, f, ref, 100, 350)
	assert.Equal(t, [][2]uint64{{301, 350}}, log.take())
	requireSameRead(t, f, ref, 200, 400)
	assert.Equal(t, [][2]uint64{{351, 400}}, log.take())

	// The extended memo serves the whole range it now covers.
	requireSameRead(t, f, ref, 100, 400)
	assert.Empty(t, log.take())
}

// A read that starts before the last cold read, or after its end, goes to the
// log for its whole range and becomes the memo.
func TestColdUncontainedReadReplacesTheMemo(t *testing.T) {
	f, log, ref := coldForm(t, 600, plainValue)
	requireSameRead(t, f, ref, 100, 300)
	log.take()

	requireSameRead(t, f, ref, 50, 300)
	assert.Equal(t, [][2]uint64{{51, 300}}, log.take())
	requireSameRead(t, f, ref, 60, 200)
	assert.Empty(t, log.take(), "the replacing read is the memo now")

	requireSameRead(t, f, ref, 400, 450)
	assert.Equal(t, [][2]uint64{{401, 450}}, log.take())
	requireSameRead(t, f, ref, 50, 100)
	assert.Equal(t, [][2]uint64{{51, 100}}, log.take(), "the earlier range was replaced")
}

// A read crossing the window joins the memo's part and the resident tail.
func TestColdReadThroughTheWindow(t *testing.T) {
	f, _, ref := coldForm(t, 600, plainValue)
	_, head := f.Snapshot()
	requireSameRead(t, f, ref, 100, head)
	requireSameRead(t, f, ref, 120, head)
}

// Callers own what they get back: appending to it or editing it does not
// change a later read.
func TestColdReadReturnsAFreshSlice(t *testing.T) {
	f, _, ref := coldForm(t, 600, plainValue)
	got := requireSameRead(t, f, ref, 100, 300)
	got[0].Version = 999999
	_ = append(got[:10], store.VersionedPatch{Version: 123456})
	more := requireSameRead(t, f, ref, 100, 350)
	_ = append(more[:5], store.VersionedPatch{Version: 7})
	requireSameRead(t, f, ref, 100, 300)
	requireSameRead(t, f, ref, 100, 350)
}

// The memo is bounded by bytes as well as count: a cold read larger than the
// bound is not kept, so the next read inside it decodes the log again.
func TestColdMemoIsBoundedByBytes(t *testing.T) {
	big := strings.Repeat("x", 4000)
	f, log, ref := coldForm(t, 400, func(i int) string { return fmt.Sprintf("%q", fmt.Sprintf("%d%s", i, big)) })
	requireSameRead(t, f, ref, 10, 300) // ~290 patches of ~4 KB: over 512 KiB
	log.take()
	requireSameRead(t, f, ref, 20, 100)
	assert.Equal(t, [][2]uint64{{21, 100}}, log.take(), "an over-bound read must not be memoized")

	// An extension that crosses the bound drops the memo too.
	requireSameRead(t, f, ref, 20, 120)
	requireSameRead(t, f, ref, 20, 300)
	log.take()
	requireSameRead(t, f, ref, 30, 110)
	assert.Equal(t, [][2]uint64{{31, 110}}, log.take())
}

// Concurrent readers of overlapping cold ranges all see a log read's result.
func TestColdReadsRace(t *testing.T) {
	f, _, ref := coldForm(t, 600, plainValue)
	want := map[[2]uint64][]uint64{}
	for _, r := range [][2]uint64{{100, 200}, {100, 260}, {150, 300}, {50, 120}, {100, 330}} {
		ps, err := ref.PatchesBetween(r[0], r[1])
		require.NoError(t, err)
		want[r] = versions(ps)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				for r, w := range want {
					ps, err := f.PatchesBetween(r[0], r[1])
					if err != nil || !assert.Equal(t, w, versions(ps)) {
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
