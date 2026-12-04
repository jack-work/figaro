package cli

import (
	"sync"
	"testing"
	"time"
)

type fakeResizeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeResizeTimer
}

type fakeResizeTimer struct {
	c      *fakeResizeClock
	at     time.Time
	f      func()
	active bool
}

func (c *fakeResizeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeResizeClock) AfterFunc(d time.Duration, f func()) resizeTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeResizeTimer{c: c, at: c.now.Add(d), f: f, active: true}
	c.timers = append(c.timers, t)
	return t
}

func (t *fakeResizeTimer) Reset(d time.Duration) bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.active
	t.active = true
	t.at = t.c.now.Add(d)
	return was
}

func (t *fakeResizeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.active
	t.active = false
	return was
}

func (c *fakeResizeClock) advance(d time.Duration) {
	end := c.Now().Add(d)
	for {
		c.mu.Lock()
		var next *fakeResizeTimer
		for _, t := range c.timers {
			if t.active && !t.at.After(end) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = end
			c.mu.Unlock()
			return
		}
		next.active = false
		if next.at.After(c.now) {
			c.now = next.at
		}
		f := next.f
		c.mu.Unlock()
		f()
	}
}

func resizeAppliedOn(c *fakeResizeClock, quiet, maxWait time.Duration) (*resizeDebounce, *[][2]int) {
	var applied [][2]int
	d := newResizeDebounceOn(c, quiet, maxWait, func(w, h int) { applied = append(applied, [2]int{w, h}) })
	return d, &applied
}

func TestAnEventInsideTheQuietWindowPushesTheSettleBack(t *testing.T) {
	c := &fakeResizeClock{now: time.Unix(0, 0)}
	d, applied := resizeAppliedOn(c, 60*time.Millisecond, 0)
	d.Event(80, 24)
	c.advance(50 * time.Millisecond)
	d.Event(90, 24)
	c.advance(50 * time.Millisecond)
	if len(*applied) != 0 {
		t.Fatalf("settled at %v while events were still arriving every 50 ms", *applied)
	}
	c.advance(10 * time.Millisecond)
	if len(*applied) != 1 || (*applied)[0] != [2]int{90, 24} {
		t.Fatalf("applied %v, want one settle at 90x24 once 60 ms passed quietly", *applied)
	}
}

func TestALongDragSettlesEveryMaxWaitAndOnceMoreAfterTheLastEvent(t *testing.T) {
	c := &fakeResizeClock{now: time.Unix(0, 0)}
	d, applied := resizeAppliedOn(c, 60*time.Millisecond, 400*time.Millisecond)
	for i := range 100 {
		d.Event(60+i, 24)
		c.advance(16 * time.Millisecond)
	}
	mid := len(*applied)
	if mid < 3 || mid > 5 {
		t.Fatalf("%d settles during a 1.6 s drag with a 400 ms max wait, want 3 to 5", mid)
	}
	c.advance(60 * time.Millisecond)
	got := *applied
	if got[len(got)-1] != [2]int{159, 24} {
		t.Fatalf("applied %v, want the last settle at the last size 159x24", got)
	}
	if len(got) > mid+1 {
		t.Fatalf("%d settles after the drag stopped, want at most one more", len(got)-mid)
	}
}

func TestWithoutAMaxWaitADragNeverSettlesUntilItStops(t *testing.T) {
	c := &fakeResizeClock{now: time.Unix(0, 0)}
	d, applied := resizeAppliedOn(c, 60*time.Millisecond, 0)
	for i := range 100 {
		d.Event(60+i, 24)
		c.advance(16 * time.Millisecond)
	}
	if len(*applied) != 0 {
		t.Fatalf("settled %d times mid-drag with no max wait", len(*applied))
	}
}

func TestASettleThatMaxWaitFiredIsNotRepeatedWhenTheOldQuietTimerLands(t *testing.T) {
	c := &fakeResizeClock{now: time.Unix(0, 0)}
	d, applied := resizeAppliedOn(c, 60*time.Millisecond, 50*time.Millisecond)
	d.Event(80, 24)
	c.advance(49 * time.Millisecond)
	d.Event(81, 24)
	c.advance(200 * time.Millisecond)
	if len(*applied) != 1 || (*applied)[0] != [2]int{81, 24} {
		t.Fatalf("applied %v, want exactly one settle at 81x24", *applied)
	}
}
