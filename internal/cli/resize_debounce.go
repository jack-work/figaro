package cli

import (
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/mark"
)

const (
	resizeQuiet   = 60 * time.Millisecond
	resizeMaxWait = 400 * time.Millisecond
)

var markResize = mark.Mark

type resizeTimer interface {
	Reset(time.Duration) bool
	Stop() bool
}

type resizeClock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) resizeTimer
}

type wallResizeClock struct{}

func (wallResizeClock) Now() time.Time { return time.Now() }

func (wallResizeClock) AfterFunc(d time.Duration, f func()) resizeTimer {
	return time.AfterFunc(d, f)
}

type resizeDebounce struct {
	mu      sync.Mutex
	clock   resizeClock
	quiet   time.Duration
	maxWait time.Duration
	apply   func(w, h int)
	idle    resizeTimer
	cap     resizeTimer
	w, h    int
	stopped bool
	events  int
	first   time.Time
	gen     int
}

func newResizeDebounce(quiet, maxWait time.Duration, apply func(w, h int)) *resizeDebounce {
	return newResizeDebounceOn(wallResizeClock{}, quiet, maxWait, apply)
}

func newResizeDebounceOn(clock resizeClock, quiet, maxWait time.Duration, apply func(w, h int)) *resizeDebounce {
	return &resizeDebounce{clock: clock, quiet: quiet, maxWait: maxWait, apply: apply}
}

func (d *resizeDebounce) Event(w, h int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return
	}
	d.w, d.h = w, h
	markResize("resize.event", "w", w, "h", h)
	gen := d.gen
	if d.events == 0 {
		d.first = d.clock.Now()
		if d.maxWait > 0 {
			d.cap = d.clock.AfterFunc(d.maxWait, func() { d.settle(gen) })
		}
	}
	d.events++
	if d.idle == nil {
		d.idle = d.clock.AfterFunc(d.quiet, func() { d.settle(gen) })
		return
	}
	d.idle.Reset(d.quiet)
}

func (d *resizeDebounce) settle(gen int) {
	d.mu.Lock()
	if d.stopped || gen != d.gen || d.events == 0 {
		d.mu.Unlock()
		return
	}
	w, h := d.w, d.h
	events, burst := d.events, d.clock.Now().Sub(d.first)
	d.gen++
	d.events = 0
	if d.idle != nil {
		d.idle.Stop()
		d.idle = nil
	}
	if d.cap != nil {
		d.cap.Stop()
		d.cap = nil
	}
	d.mu.Unlock()
	markResize("resize.settle", "w", w, "h", h, "events", events, "ms", float64(burst)/float64(time.Millisecond))
	d.apply(w, h)
}

func (d *resizeDebounce) Stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = true
	if d.idle != nil {
		d.idle.Stop()
	}
	if d.cap != nil {
		d.cap.Stop()
	}
}
