package store

// What the provider pays per Send to learn what a form did between two
// stamps. Delta is the warm case (the last patch with N behind it); Whole is
// the cold case and the first sighting of a studied form.
// benchstat compares like with like.

import (
	"fmt"
	"sync"
	"testing"
)

func benchFormWithHistory(b *testing.B, patches int) (*XwalBackend, string) {
	b.Helper()
	be, err := NewXwalBackend(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { be.Close() })
	outfit, err := be.CreateOutfit("perf", patchSet(map[string]string{"system.model": "m"}))
	if err != nil {
		b.Fatal(err)
	}
	id, err := be.CreateConversation(outfit)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < patches; i++ {
		if _, err := be.ApplyForm(id, patchSet(map[string]string{
			fmt.Sprintf("key%d", i%100): fmt.Sprintf("value%d", i),
		})); err != nil {
			b.Fatal(err)
		}
	}
	return be, id
}

// deltaPerSend is the warm translate: the transitions between the previous
// stamp and the current one.
func deltaPerSend(b *testing.B, history int) {
	be, id := benchFormWithHistory(b, history)
	version, err := be.FormVersion(id)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ps, err := be.FormPatchesBetween(id, version-1, version)
		if err != nil {
			b.Fatal(err)
		}
		if len(ps) != 1 {
			b.Fatalf("want 1 patch, got %d", len(ps))
		}
	}
}

// wholePerSend is the cold translate and the first sighting of a studied
// form: everything up to the stamp.
func wholePerSend(b *testing.B, history int) {
	be, id := benchFormWithHistory(b, history)
	version, err := be.FormVersion(id)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ps, err := be.FormPatchesBetween(id, 0, version)
		if err != nil {
			b.Fatal(err)
		}
		if len(ps) == 0 {
			b.Fatal("want the history, got nothing")
		}
	}
}

func BenchmarkFormDeltaPerSend100(b *testing.B)   { deltaPerSend(b, 100) }
func BenchmarkFormDeltaPerSend1000(b *testing.B)  { deltaPerSend(b, 1000) }
func BenchmarkFormDeltaPerSend10000(b *testing.B) { deltaPerSend(b, 10000) }

func BenchmarkFormWholePerSend100(b *testing.B)   { wholePerSend(b, 100) }
func BenchmarkFormWholePerSend1000(b *testing.B)  { wholePerSend(b, 1000) }
func BenchmarkFormWholePerSend10000(b *testing.B) { wholePerSend(b, 10000) }

// A studying aria pays the accessor cost once per observed form per Send; the
// slope in observed forms decides whether a figaro can watch many things or few.
func studiedSetPerSend(b *testing.B, observed, history int) {
	be, err := NewXwalBackend(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	defer be.Close()
	ids := make([]string, observed)
	for f := range ids {
		id, _, err := be.CreateForm("", patchSet(map[string]string{"brief": "v0"}))
		if err != nil {
			b.Fatal(err)
		}
		for i := 0; i < history; i++ {
			if _, err := be.ApplyForm(id, patchSet(map[string]string{
				"brief": fmt.Sprintf("v%d", i+1),
			})); err != nil {
				b.Fatal(err)
			}
		}
		ids[f] = id
	}
	versions := make([]uint64, observed)
	for i, id := range ids {
		v, err := be.FormVersion(id)
		if err != nil {
			b.Fatal(err)
		}
		versions[i] = v
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for f, id := range ids {
			if _, err := be.FormPatchesBetween(id, versions[f]-1, versions[f]); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkStudiedSetPerSend8x500(b *testing.B)  { studiedSetPerSend(b, 8, 500) }
func BenchmarkStudiedSetPerSend50x500(b *testing.B) { studiedSetPerSend(b, 50, 500) }

// accessorRange is the seam: the one place a benchmark in this package asks
// what a form did between two stamps, so a before/after suite recompiles
// unchanged when the internals swap.
func accessorRange(be *XwalBackend, id string, after, upTo uint64) ([]VersionedPatch, error) {
	return be.FormPatchesBetween(id, after, upTo)
}

// The number to watch is syncs per patch, not ns/op alone: group commit is
// what makes a mandatory fsync affordable.
func applyContended(b *testing.B, writers int) {
	be, id := benchFormWithHistory(b, 8)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				if _, err := be.ApplyForm(id, patchSet(map[string]string{
					fmt.Sprintf("k%d", w): fmt.Sprintf("v%d", i),
				})); err != nil {
					b.Error(err)
				}
			}(w)
		}
		wg.Wait()
	}
	b.ReportMetric(float64(writers), "writers")
}

func BenchmarkFormApplyContended1(b *testing.B)   { applyContended(b, 1) }
func BenchmarkFormApplyContended8(b *testing.B)   { applyContended(b, 8) }
func BenchmarkFormApplyContended64(b *testing.B)  { applyContended(b, 64) }
func BenchmarkFormApplyContended256(b *testing.B) { applyContended(b, 256) }

// Independent forms must stay independent: one lock per form, one drainer
// per form, and nothing shared but the store.
func BenchmarkFormApplyManyForms(b *testing.B) {
	be, err := NewXwalBackend(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	defer be.Close()
	const forms = 16
	ids := make([]string, forms)
	for i := range ids {
		id, _, err := be.CreateForm("", patchSet(map[string]string{"seed": "0"}))
		if err != nil {
			b.Fatal(err)
		}
		ids[i] = id
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		for f := range ids {
			wg.Add(1)
			go func(f int) {
				defer wg.Done()
				if _, err := be.ApplyForm(ids[f], patchSet(map[string]string{
					"k": fmt.Sprintf("v%d", i),
				})); err != nil {
					b.Error(err)
				}
			}(f)
		}
		wg.Wait()
	}
}

// coldDeltaBelowWindow is the retranslate: one small range deep in a history
// the resident window no longer holds, paid once per IR record. The patch
// window is set small so the range is genuinely below it.
func coldDeltaBelowWindow(b *testing.B, history, at int) {
	SetPatchWindow(64)
	b.Cleanup(func() { SetPatchWindow(2048) })
	be, id := benchFormWithHistory(b, history)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ps, err := be.FormPatchesBetween(id, uint64(at), uint64(at+1))
		if err != nil {
			b.Fatal(err)
		}
		if len(ps) != 1 {
			b.Fatalf("want 1 patch below the window, got %d", len(ps))
		}
	}
}

func BenchmarkFormColdDeltaAt500(b *testing.B)  { coldDeltaBelowWindow(b, 2000, 500) }
func BenchmarkFormColdDeltaAt1500(b *testing.B) { coldDeltaBelowWindow(b, 2000, 1500) }

// coldTurnOpenings is the turn opening on a busy studied form: each turn
// re-reads its window's deltas from the window's start (the same version for
// every turn of the window) up to the head, which has moved by perTurn, and
// all of it lies below the resident window. A window holds turnsPerWindow
// turns, then the next one starts where it ended. Reads only move forward, as
// a live form's do: when the history runs out, the store is reopened (outside
// the timer) and the walk starts again.
func coldTurnOpenings(b *testing.B, history, perTurn, turnsPerWindow int) {
	SetPatchWindow(64)
	b.Cleanup(func() { SetPatchWindow(2048) })
	dir := b.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		b.Fatal(err)
	}
	outfit, err := be.CreateOutfit("perf", patchSet(map[string]string{"system.model": "m"}))
	if err != nil {
		b.Fatal(err)
	}
	id, err := be.CreateConversation(outfit)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < history; i++ {
		if _, err := be.ApplyForm(id, patchSet(map[string]string{
			fmt.Sprintf("key%d", i%100): fmt.Sprintf("value%d", i),
		})); err != nil {
			b.Fatal(err)
		}
	}
	b.Cleanup(func() { be.Close() })
	span := perTurn * turnsPerWindow
	windows := (history - 600) / span
	pass := windows * turnsPerWindow
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i > 0 && i%pass == 0 {
			b.StopTimer()
			be.Close()
			if be, err = NewXwalBackend(dir, 0); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
		w, k := (i%pass)/turnsPerWindow, i%turnsPerWindow+1
		start := uint64(1 + w*span)
		ps, err := be.FormPatchesBetween(id, start, start+uint64(k*perTurn))
		if err != nil {
			b.Fatal(err)
		}
		if len(ps) != k*perTurn {
			b.Fatalf("turn %d of window %d: want %d patches, got %d", k, w, k*perTurn, len(ps))
		}
	}
}

func BenchmarkFormColdTurnOpenings10x20(b *testing.B) { coldTurnOpenings(b, 2000, 10, 20) }
func BenchmarkFormColdTurnOpenings50x8(b *testing.B)  { coldTurnOpenings(b, 2000, 50, 8) }
