package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/figwal/segment"
)

type inheritWorld struct {
	root  string
	byRef bool
	fold  func([]byte, [][]byte) ([]byte, error)
	logs  []*Log
	from  []int
	base  []uint64
}

func (w *inheritWorld) opts(parent *Log) Options {
	fold := w.fold
	if fold == nil {
		fold = sumFold
	}
	return Options{
		Codec:         segment.BinaryCodec{},
		SegmentSize:   160,
		OnSegmentOpen: fold,
		InheritByRef:  w.byRef,
		Parent:        parent,
	}
}

func (w *inheritWorld) dir(i int) string { return filepath.Join(w.root, fmt.Sprintf("n%03d", i)) }

func (w *inheritWorld) open(t *testing.T, i int) {
	t.Helper()
	var parent *Log
	if w.from[i] >= 0 {
		parent = w.logs[w.from[i]]
	}
	l, err := Open(w.dir(i), w.opts(parent))
	if err != nil {
		t.Fatalf("open n%03d: %v", i, err)
	}
	w.logs[i] = l
}

func (w *inheritWorld) add(t *testing.T, from int, base uint64) int {
	t.Helper()
	i := len(w.logs)
	w.logs, w.from, w.base = append(w.logs, nil), append(w.from, from), append(w.base, base)
	if err := os.MkdirAll(w.dir(i), 0o755); err != nil {
		t.Fatal(err)
	}
	if from >= 0 {
		if err := writeForkMarker(w.dir(i), base); err != nil {
			t.Fatal(err)
		}
	}
	w.open(t, i)
	return i
}

func (w *inheritWorld) reopen(t *testing.T) {
	t.Helper()
	for i := len(w.logs) - 1; i >= 0; i-- {
		if err := w.logs[i].Close(); err != nil {
			t.Fatal(err)
		}
	}
	for i := range w.logs {
		w.open(t, i)
	}
}

func (w *inheritWorld) close() {
	for i := len(w.logs) - 1; i >= 0; i-- {
		_ = w.logs[i].Close()
	}
}

func lastOf(l *Log) uint64 {
	if l.isEmptyLocked() {
		if l.forkBase > 0 {
			return l.forkBase - 1
		}
		return 0
	}
	return l.LastIndex()
}

func buildInheritWorlds(t *testing.T, seed uint64) (*inheritWorld, *inheritWorld) {
	t.Helper()
	return buildWorlds(t, seed, true)
}

func buildWorlds(t *testing.T, seed uint64, byRef bool) (*inheritWorld, *inheritWorld) {
	t.Helper()
	ref := &inheritWorld{root: t.TempDir(), byRef: byRef}
	cp := &inheritWorld{root: t.TempDir(), byRef: false}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	worlds := []*inheritWorld{ref, cp}
	for _, w := range worlds {
		w.add(t, -1, 0)
	}
	for step := 0; step < 400; step++ {
		n := len(ref.logs)
		switch op := rng.IntN(10); {
		case op < 2 && n < 40:
			from := rng.IntN(n)
			if rng.IntN(3) == 0 {
				from = n - 1
			}
			last := lastOf(ref.logs[from])
			if last == 0 {
				continue
			}
			base := uint64(rng.IntN(int(last))) + 2
			for _, w := range worlds {
				w.add(t, from, base)
			}
		case op == 2:
			for _, w := range worlds {
				w.reopen(t)
			}
		default:
			i := rng.IntN(n)
			v := rng.Uint64N(1000)
			for _, w := range worlds {
				l := w.logs[i]
				if err := l.Write(lastOf(l)+1, u64(v)); err != nil {
					t.Fatalf("write n%03d: %v", i, err)
				}
			}
		}
	}
	return ref, cp
}

func requireSameReads(t *testing.T, ref, cp *inheritWorld) {
	t.Helper()
	for i := range ref.logs {
		a, b := ref.logs[i], cp.logs[i]
		last := lastOf(b)
		if got := lastOf(a); got != last {
			t.Fatalf("n%03d: last %d, want %d", i, got, last)
		}
		for idx := uint64(1); idx <= last; idx++ {
			sa, err := a.StateAt(idx)
			if err != nil {
				t.Fatalf("n%03d StateAt(%d) by reference: %v", i, idx, err)
			}
			sb, err := b.StateAt(idx)
			if err != nil {
				t.Fatalf("n%03d StateAt(%d) copied: %v", i, idx, err)
			}
			if !bytes.Equal(sa, sb) {
				t.Fatalf("n%03d StateAt(%d): %d by reference, %d copied", i, idx, deU64(sa), deU64(sb))
			}
			ha, baseA, err := a.SegmentHeaderAt(idx)
			if err != nil {
				t.Fatalf("n%03d SegmentHeaderAt(%d): %v", i, idx, err)
			}
			hb, baseB, err := b.SegmentHeaderAt(idx)
			if err != nil {
				t.Fatalf("n%03d SegmentHeaderAt(%d) copied: %v", i, idx, err)
			}
			if !bytes.Equal(ha, hb) || baseA != baseB {
				t.Fatalf("n%03d SegmentHeaderAt(%d): (%d,%d) by reference, (%d,%d) copied", i, idx, deU64(ha), baseA, deU64(hb), baseB)
			}
		}
	}
}

func TestAForkThatInheritsByReferenceReadsWhatACopyReads(t *testing.T) {
	for seed := uint64(1); seed <= 12; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			ref, cp := buildInheritWorlds(t, seed)
			defer ref.close()
			defer cp.close()
			inheriting := 0
			for _, l := range ref.logs {
				if l.InheritingSegment() > 0 {
					inheriting++
				}
			}
			if inheriting == 0 {
				t.Fatal("no fork inherits by reference: the comparison proves nothing")
			}
			requireSameReads(t, ref, cp)
			ref.reopen(t)
			cp.reopen(t)
			requireSameReads(t, ref, cp)
		})
	}
}

func TestNoReadResolvesMoreThanTheDepthCap(t *testing.T) {
	w := &inheritWorld{root: t.TempDir(), byRef: true}
	defer w.close()
	prev := w.add(t, -1, 0)
	if err := w.logs[prev].Write(1, u64(1)); err != nil {
		t.Fatal(err)
	}
	var depths []int
	for range 2*MaxInheritDepth + 1 {
		base := lastOf(w.logs[prev]) + 1
		next := w.add(t, prev, base)
		if err := w.logs[next].Write(base, u64(1)); err != nil {
			t.Fatal(err)
		}
		d, err := w.logs[next].InheritDepth(base)
		if err != nil {
			t.Fatal(err)
		}
		depths = append(depths, d)
		prev = next
	}
	sawCopy := false
	for i, d := range depths {
		if d > MaxInheritDepth {
			t.Fatalf("fork %d resolves %d references, cap %d: %v", i, d, MaxInheritDepth, depths)
		}
		if d == 0 {
			sawCopy = true
		}
	}
	if !sawCopy {
		t.Fatalf("a chain deeper than the cap never wrote its own watermark: %v", depths)
	}
	want := uint64(len(depths) + 1)
	got, err := w.logs[prev].StateAt(lastOf(w.logs[prev]))
	if err != nil {
		t.Fatal(err)
	}
	if deU64(got) != want {
		t.Fatalf("state at the tip %d, want %d", deU64(got), want)
	}
}

func TestAForkThatInheritsByReferenceWritesNoWatermarkOfItsOwn(t *testing.T) {
	sizes := map[bool]int64{}
	for _, byRef := range []bool{true, false} {
		w := &inheritWorld{root: t.TempDir(), byRef: byRef, fold: func(prev []byte, sealed [][]byte) ([]byte, error) {
			h, err := sumFold(prev, sealed)
			return append(h, make([]byte, 4096)...), err
		}}
		root := w.add(t, -1, 0)
		for i := uint64(1); i <= 3; i++ {
			if err := w.logs[root].Write(i, u64(i)); err != nil {
				t.Fatal(err)
			}
		}
		child := w.add(t, root, 4)
		if err := w.logs[child].Write(4, u64(4)); err != nil {
			t.Fatal(err)
		}
		w.close()
		fi, err := os.Stat(filepath.Join(w.dir(child), fmt.Sprintf("%0*d%s", segNameWidth, 4, segment.BinaryCodec{}.FileExt())))
		if err != nil {
			t.Fatal(err)
		}
		sizes[byRef] = fi.Size()
	}
	if sizes[true] >= sizes[false] {
		t.Fatalf("fork-first segment %d bytes by reference, %d copied", sizes[true], sizes[false])
	}
}

func dirBytes(t *testing.T, root string) int64 {
	t.Helper()
	var n int64
	err := filepath.Walk(root, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAForkBornWithACopiedWatermarkTurnsItIntoAReferenceAndReadsTheSame(t *testing.T) {
	for seed := uint64(1); seed <= 8; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			legacy, cp := buildWorlds(t, seed, false)
			defer cp.close()
			defer legacy.close()
			legacy.byRef = true
			legacy.reopen(t)
			converted := 0
			for i, l := range legacy.logs {
				saved, err := l.InheritOwnWatermark(bytes.Equal)
				if err != nil {
					t.Fatalf("n%03d: %v", i, err)
				}
				if l.InheritingSegment() > 0 {
					converted++
					if saved < 0 {
						t.Fatalf("n%03d grew by %d bytes", i, -saved)
					}
				}
				if d, err := l.InheritDepth(lastOf(l)); err != nil || d > MaxInheritDepth {
					t.Fatalf("n%03d resolves %d references (%v)", i, d, err)
				}
			}
			if converted == 0 {
				t.Fatal("no fork turned its watermark into a reference")
			}
			requireSameReads(t, legacy, cp)
			legacy.reopen(t)
			cp.reopen(t)
			requireSameReads(t, legacy, cp)
		})
	}
}

func TestAWatermarkThatDiffersFromItsParentsStateStaysACopy(t *testing.T) {
	w := &inheritWorld{root: t.TempDir(), byRef: false}
	defer w.close()
	root := w.add(t, -1, 0)
	for i := uint64(1); i <= 3; i++ {
		if err := w.logs[root].Write(i, u64(i)); err != nil {
			t.Fatal(err)
		}
	}
	child := w.add(t, root, 4)
	if err := w.logs[child].Write(4, u64(4)); err != nil {
		t.Fatal(err)
	}
	want, err := w.logs[child].StateAt(4)
	if err != nil {
		t.Fatal(err)
	}
	w.byRef = true
	w.reopen(t)
	if _, err := w.logs[child].InheritOwnWatermark(func(a, b []byte) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if w.logs[child].InheritingSegment() != 0 {
		t.Fatal("a watermark that does not match its parent became a reference")
	}
	got, err := w.logs[child].StateAt(4)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("state %d, want %d", deU64(got), deU64(want))
	}
}

func TestAConversionKilledBetweenItsMarkerAndItsRewriteReadsTheSame(t *testing.T) {
	for _, rewritten := range []bool{false, true} {
		t.Run(fmt.Sprint("rewritten=", rewritten), func(t *testing.T) {
			w := &inheritWorld{root: t.TempDir(), byRef: false}
			defer w.close()
			root := w.add(t, -1, 0)
			for i := uint64(1); i <= 5; i++ {
				if err := w.logs[root].Write(i, u64(i)); err != nil {
					t.Fatal(err)
				}
			}
			child := w.add(t, root, 4)
			for i := uint64(4); i <= 9; i++ {
				if err := w.logs[child].Write(i, u64(10*i)); err != nil {
					t.Fatal(err)
				}
			}
			want := map[uint64][]byte{}
			for i := uint64(1); i <= lastOf(w.logs[child]); i++ {
				s, err := w.logs[child].StateAt(i)
				if err != nil {
					t.Fatal(err)
				}
				want[i] = s
			}
			if err := writeIndexFile(w.dir(child), inheritsName, 4); err != nil {
				t.Fatal(err)
			}
			if rewritten {
				l := w.logs[child]
				l.mu.Lock()
				path := filepath.Join(l.dir, l.segName(4))
				count := uint64(0)
				for _, ss := range l.sealed {
					if ss.BaseIndex() == 4 {
						s, err := l.openSealed(ss)
						if err != nil {
							l.mu.Unlock()
							t.Fatal(err)
						}
						count = s.Count()
					}
				}
				if count == 0 && l.active != nil && l.active.BaseIndex() == 4 {
					count = l.active.Count()
				}
				err := l.rewriteSegmentWith(path, 4, count, []byte(`{}`))
				l.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			w.byRef = true
			w.reopen(t)
			for i, s := range want {
				got, err := w.logs[child].StateAt(i)
				if err != nil {
					t.Fatalf("StateAt(%d): %v", i, err)
				}
				if !bytes.Equal(got, s) {
					t.Fatalf("StateAt(%d) = %d after a killed conversion, want %d", i, deU64(got), deU64(s))
				}
			}
		})
	}
}

func TestAnInheritedHeaderIsResolvedWithoutHoldingTheForksLock(t *testing.T) {
	var gate atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	w := &inheritWorld{root: t.TempDir(), byRef: true, fold: func(prev []byte, sealed [][]byte) ([]byte, error) {
		if sealed == nil && gate.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return sumFold(prev, sealed)
	}}
	defer w.close()
	defer unblock()
	root := w.add(t, -1, 0)
	for i := uint64(1); i <= 3; i++ {
		if err := w.logs[root].Write(i, u64(i)); err != nil {
			t.Fatal(err)
		}
	}
	child := w.add(t, root, 4)
	if err := w.logs[child].Write(4, u64(4)); err != nil {
		t.Fatal(err)
	}
	w.reopen(t)
	c := w.logs[child]
	if c.InheritingSegment() == 0 {
		t.Fatal("the fork does not inherit by reference: the test proves nothing")
	}
	gate.Store(true)
	read := make(chan []byte, 1)
	go func() {
		h, _, err := c.SegmentHeaderAt(4)
		if err != nil {
			t.Error(err)
		}
		read <- h
	}()
	<-entered
	wrote := make(chan error, 1)
	go func() { wrote <- c.Write(5, u64(5)) }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write waited for a read that was resolving the inherited header from the parent")
	}
	unblock()
	if got := deU64(<-read); got != 6 {
		t.Fatalf("inherited header %d, want 6", got)
	}
}

func TestAConversionPlannedWhileAWriteLandsLeavesTheForkACopyThatReadsTheSame(t *testing.T) {
	var gate atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	w := &inheritWorld{root: t.TempDir(), byRef: false, fold: func(prev []byte, sealed [][]byte) ([]byte, error) {
		if sealed == nil && gate.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return sumFold(prev, sealed)
	}}
	defer w.close()
	defer unblock()
	root := w.add(t, -1, 0)
	for i := uint64(1); i <= 3; i++ {
		if err := w.logs[root].Write(i, u64(i)); err != nil {
			t.Fatal(err)
		}
	}
	child := w.add(t, root, 4)
	if err := w.logs[child].Write(4, u64(4)); err != nil {
		t.Fatal(err)
	}
	w.byRef = true
	w.reopen(t)
	c := w.logs[child]
	gate.Store(true)
	converted := make(chan error, 1)
	go func() {
		_, err := c.InheritOwnWatermark(bytes.Equal)
		converted <- err
	}()
	<-entered
	wrote := make(chan error, 1)
	go func() { wrote <- c.Write(5, u64(5)) }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write waited for a conversion that was still resolving the parent's state")
	}
	unblock()
	if err := <-converted; err != nil {
		t.Fatal(err)
	}
	if c.InheritingSegment() != 0 {
		t.Fatal("a conversion planned before a write landed went ahead over the write")
	}
	for idx, want := range map[uint64]uint64{4: 10, 5: 15} {
		got, err := c.StateAt(idx)
		if err != nil {
			t.Fatal(err)
		}
		if deU64(got) != want {
			t.Fatalf("state at %d is %d, want %d", idx, deU64(got), want)
		}
	}
}

func TestAWriteThatRotatesOutOfAnInheritingSegmentResolvesTheParentBeforeItsLock(t *testing.T) {
	var gate atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	w := &inheritWorld{root: t.TempDir(), byRef: true, fold: func(prev []byte, sealed [][]byte) ([]byte, error) {
		if sealed == nil && gate.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return sumFold(prev, sealed)
	}}
	defer w.close()
	defer unblock()
	root := w.add(t, -1, 0)
	for i := uint64(1); i <= 3; i++ {
		if err := w.logs[root].Write(i, u64(i)); err != nil {
			t.Fatal(err)
		}
	}
	child := w.add(t, root, 4)
	if err := w.logs[child].Write(4, u64(4)); err != nil {
		t.Fatal(err)
	}
	w.reopen(t)
	c := w.logs[child]
	if c.InheritingSegment() == 0 {
		t.Fatal("the fork does not inherit by reference: the test proves nothing")
	}
	gate.Store(true)
	wrote := make(chan error, 1)
	go func() {
		for idx := uint64(5); idx < 60; idx++ {
			if err := c.Write(idx, u64(idx)); err != nil {
				wrote <- err
				return
			}
		}
		wrote <- nil
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no write resolved the inherited header: the test proves nothing")
	}
	read := make(chan struct{})
	go func() {
		c.IsReadOnly()
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("a read waited for a write that was resolving the inherited header from the parent")
	}
	unblock()
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
}

func TestAConversionPlannedOnASealedSegmentDeclinesWhenTheLogMovesUnderIt(t *testing.T) {
	rows := []struct {
		name string
		move func(t *testing.T, c *Log, next uint64) uint64
	}{
		{"the active segment rotates", func(t *testing.T, c *Log, next uint64) uint64 {
			segments := len(c.SegmentBaseIndexes())
			for len(c.SegmentBaseIndexes()) == segments {
				if err := c.Write(next, u64(next)); err != nil {
					t.Fatal(err)
				}
				next++
			}
			return next
		}},
		{"the log is cut back into its first segment", func(t *testing.T, c *Log, next uint64) uint64 {
			if err := c.TruncateFrom(5); err != nil {
				t.Fatal(err)
			}
			for next = 5; next < 9; next++ {
				if err := c.Write(next, u64(next)); err != nil {
					t.Fatal(err)
				}
			}
			return next
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var gate atomic.Bool
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			w := &inheritWorld{root: t.TempDir(), byRef: false, fold: func(prev []byte, sealed [][]byte) ([]byte, error) {
				if sealed == nil && gate.CompareAndSwap(true, false) {
					close(entered)
					<-release
				}
				return sumFold(prev, sealed)
			}}
			defer w.close()
			defer unblock()
			root := w.add(t, -1, 0)
			for i := uint64(1); i <= 3; i++ {
				if err := w.logs[root].Write(i, u64(i)); err != nil {
					t.Fatal(err)
				}
			}
			child := w.add(t, root, 4)
			next := uint64(4)
			for ; next < 40; next++ {
				if err := w.logs[child].Write(next, u64(next)); err != nil {
					t.Fatal(err)
				}
			}
			w.byRef = true
			w.reopen(t)
			c := w.logs[child]
			if len(c.SegmentBaseIndexes()) < 3 {
				t.Fatalf("the fork has %d segments: the sealed path is not under test", len(c.SegmentBaseIndexes()))
			}
			gate.Store(true)
			converted := make(chan error, 1)
			go func() {
				_, err := c.InheritOwnWatermark(bytes.Equal)
				converted <- err
			}()
			<-entered
			next = row.move(t, c, next)
			unblock()
			if err := <-converted; err != nil {
				t.Fatal(err)
			}
			if c.InheritingSegment() != 0 {
				t.Fatal("a conversion planned before the log moved went ahead over it")
			}
			want := uint64(6)
			for i := uint64(4); i < next; i++ {
				want += i
			}
			got, err := c.StateAt(next - 1)
			if err != nil {
				t.Fatal(err)
			}
			if deU64(got) != want {
				t.Fatalf("state at %d is %d, want %d", next-1, deU64(got), want)
			}
		})
	}
}

func TestAForkPointTheParentNoLongerHoldsIsRefusedWhetherTheForkInheritsByReferenceOrByCopy(t *testing.T) {
	for _, byRef := range []bool{false, true} {
		t.Run(fmt.Sprint("byRef=", byRef), func(t *testing.T) {
			w := &inheritWorld{root: t.TempDir(), byRef: byRef}
			defer w.close()
			root := w.add(t, -1, 0)
			for i := uint64(1); i <= 40; i++ {
				if err := w.logs[root].Write(i, u64(i)); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.logs[root].TruncateFront(30); err != nil {
				t.Fatal(err)
			}
			if first := w.logs[root].FirstIndex(); first <= 5 {
				t.Fatalf("the parent still holds index %d: the fork point is not lost", first)
			}
			child := w.add(t, root, 5)
			if err := w.logs[child].Write(5, u64(5)); err == nil {
				t.Fatal("a fork was born from a parent that no longer holds its fork point")
			}
		})
	}
}
