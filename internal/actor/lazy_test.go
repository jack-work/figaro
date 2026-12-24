package actor

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A Submit landing between an empty take and the idle CAS must still be drained.
func TestLazyExitRaceLosesNothing(t *testing.T) {
	const writers, each = 16, 400

	var got atomic.Int64
	q := NewLazy[int](8, 0, func(b []int) { got.Add(int64(len(b))) })

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := q.Submit(i); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	deadline := time.Now().Add(10 * time.Second)
	for got.Load() < writers*each && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := got.Load(); n != writers*each {
		t.Fatalf("drained %d of %d: an item was enqueued with nobody to run it", n, writers*each)
	}
}

func TestLazyOneDrainerAtATime(t *testing.T) {
	var inside atomic.Int32
	var wg sync.WaitGroup
	q := NewLazy[int](4, time.Millisecond, func(b []int) {
		if inside.Add(1) != 1 {
			t.Error("two drainers ran at once")
		}
		time.Sleep(50 * time.Microsecond)
		inside.Add(-1)
		wg.Add(-len(b))
	})
	wg.Add(500)
	for i := 0; i < 500; i++ {
		if err := q.Submit(i); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

func TestLazyGoesDormantAndReturns(t *testing.T) {
	done := make(chan struct{}, 4)
	q := NewLazy[int](1, 5*time.Millisecond, func(b []int) { done <- struct{}{} })

	if err := q.Submit(1); err != nil {
		t.Fatal(err)
	}
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for q.Running() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if q.Running() {
		t.Fatal("still running long after the linger window")
	}
	first := q.Spawns()

	if err := q.Submit(2); err != nil {
		t.Fatal(err)
	}
	<-done
	if q.Spawns() <= first {
		t.Fatal("a submit to a dormant queue did not spawn a drainer")
	}
}

// A burst inside the linger window must not spawn per item.
func TestLazyBurstSpawnsOnce(t *testing.T) {
	var seen atomic.Int64
	q := NewLazy[int](32, 200*time.Millisecond, func(b []int) { seen.Add(int64(len(b))) })
	for i := 0; i < 200; i++ {
		if err := q.Submit(i); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for seen.Load() < 200 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := q.Spawns(); n != 1 {
		t.Fatalf("a burst spawned %d drainers, want 1", n)
	}
}

func TestLazyCloseRefusesAndDrains(t *testing.T) {
	var seen atomic.Int64
	q := NewLazy[int](4, time.Millisecond, func(b []int) { seen.Add(int64(len(b))) })
	for i := 0; i < 10; i++ {
		if err := q.Submit(i); err != nil {
			t.Fatal(err)
		}
	}
	q.Close()
	if err := q.Submit(11); err != ErrLazyClosed {
		t.Fatalf("a closed queue accepted work: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for seen.Load() < 10 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if seen.Load() != 10 {
		t.Fatalf("close dropped queued work: drained %d of 10", seen.Load())
	}
}

// Order is FIFO within the queue, which the form's IfVersion guard relies on.
func TestLazyPreservesOrder(t *testing.T) {
	var mu sync.Mutex
	var order []int
	done := make(chan struct{})
	q := NewLazy[int](3, time.Millisecond, func(b []int) {
		mu.Lock()
		order = append(order, b...)
		if len(order) == 50 {
			close(done)
		}
		mu.Unlock()
	})
	for i := 0; i < 50; i++ {
		if err := q.Submit(i); err != nil {
			t.Fatal(err)
		}
	}
	<-done
	for i, v := range order {
		if v != i {
			t.Fatalf("out of order at %d: got %d", i, v)
		}
	}
}

func FuzzLazyInterleavings(f *testing.F) {
	f.Add(uint8(3), uint8(7), uint8(0))
	f.Add(uint8(1), uint8(64), uint8(9))
	f.Fuzz(func(t *testing.T, writers, batch, lingerUS uint8) {
		w := int(writers)%8 + 1
		b := int(batch)%16 + 1

		var seen atomic.Int64
		q := NewLazy[int](b, time.Duration(lingerUS)*time.Microsecond,
			func(x []int) { seen.Add(int64(len(x))) })

		var wg sync.WaitGroup
		for i := 0; i < w; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					_ = q.Submit(j)
				}
			}()
		}
		wg.Wait()
		deadline := time.Now().Add(5 * time.Second)
		for seen.Load() < int64(w*20) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if seen.Load() != int64(w*20) {
			t.Fatalf("lost work: %d of %d", seen.Load(), w*20)
		}
	})
}

// CloseAndSettle returns only once the batch in flight has finished and the
// queue is empty: a caller may then release what the drain was using.
func TestLazyCloseAndSettleWaitsForTheBatchInFlight(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var drained atomic.Int64
	q := NewLazy(1, time.Millisecond, func(batch []int) {
		if drained.Load() == 0 {
			close(entered)
			<-release
		}
		drained.Add(int64(len(batch)))
	})
	for i := 0; i < 3; i++ {
		if err := q.Submit(i); err != nil {
			t.Fatal(err)
		}
	}
	<-entered
	settled := make(chan struct{})
	go func() { q.CloseAndSettle(); close(settled) }()
	select {
	case <-settled:
		t.Fatal("CloseAndSettle returned with a batch in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseAndSettle never returned")
	}
	if got := drained.Load(); got != 3 {
		t.Fatalf("drained %d of 3 before settling", got)
	}
	if err := q.Submit(9); err == nil {
		t.Fatal("Submit accepted after CloseAndSettle")
	}
}

// Work begun before a close (a form's present fsync) reports back through the
// queue: a closed queue refuses new writes but must still run what finishes old ones.
func TestLazyFinishRunsOnAClosedQueue(t *testing.T) {
	got := make(chan int, 1)
	q := NewLazy(0, time.Millisecond, func(batch []int) {
		for _, v := range batch {
			got <- v
		}
	})
	q.Close()
	if err := q.Submit(1); err == nil {
		t.Fatal("Submit accepted after Close")
	}
	q.Finish(2)
	select {
	case v := <-got:
		if v != 2 {
			t.Fatalf("drained %d, want 2", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Finish on a closed queue was never drained")
	}
}

func TestLazyCloseAndSettleOnAnIdleQueueReturns(t *testing.T) {
	q := NewLazy(0, time.Millisecond, func([]int) {})
	done := make(chan struct{})
	go func() { q.CloseAndSettle(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseAndSettle on an idle queue never returned")
	}
}

// Defends #97: a wake token left over from an earlier Lingering->Running flip
// must not leave the drainer spinning on a failed Running->Lingering CAS.
func TestLazyStaleWakeDoesNotSpin(t *testing.T) {
	var done atomic.Int32
	q := NewLazy[int](0, 500*time.Millisecond, func(b []int) { done.Add(int32(len(b))) })
	t.Cleanup(q.Close)
	if err := q.Submit(1); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for (done.Load() != 1 || lazyState(q.st.Load()) != lazyLingering) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if lazyState(q.st.Load()) != lazyLingering {
		t.Fatal("drainer never lingered")
	}
	q.wake <- struct{}{}

	deadline = time.Now().Add(2 * time.Second)
	for q.Running() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if q.Running() {
		t.Fatal("drainer still running long after linger: spinning on a stale wake")
	}
	if err := q.Submit(2); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for done.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if done.Load() != 2 {
		t.Fatal("queue did not come back after going idle")
	}
}

func TestLazyClosesAtRestOnlyWithNothingLeft(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	q := NewLazy(1, time.Millisecond, func([]int) { entered <- struct{}{}; <-release })
	yes := func() bool { return true }
	if q.CloseAtRest(func() bool { return false }) {
		t.Fatal("closed though the caller has work left")
	}
	for range 2 {
		if err := q.Submit(1); err != nil {
			t.Fatal(err)
		}
	}
	<-entered
	if q.CloseAtRest(yes) {
		t.Fatal("closed with an item queued")
	}
	release <- struct{}{}
	<-entered
	if q.CloseAtRest(yes) {
		t.Fatal("closed while a batch is drained")
	}
	release <- struct{}{}
	for deadline := time.Now().Add(10 * time.Second); !q.CloseAtRest(yes); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("an idle queue never closed")
		}
	}
	if err := q.Submit(1); err != ErrLazyClosed {
		t.Fatalf("a submit after the close: %v", err)
	}
}
