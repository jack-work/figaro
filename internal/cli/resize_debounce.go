package cli

import (
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/mark"
)

const resizeQuiet = 60 * time.Millisecond

var markResize = mark.Mark

type resizeDebounce struct {
	mu      sync.Mutex
	quiet   time.Duration
	apply   func(w, h int)
	timer   *time.Timer
	w, h    int
	stopped bool
	events  int
	first   time.Time
}

func newResizeDebounce(quiet time.Duration, apply func(w, h int)) *resizeDebounce {
	return &resizeDebounce{quiet: quiet, apply: apply}
}

func (d *resizeDebounce) Event(w, h int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return
	}
	d.w, d.h = w, h
	if d.events == 0 {
		d.first = time.Now()
	}
	d.events++
	markResize("resize.event", "w", w, "h", h)
	if d.timer == nil {
		d.timer = time.AfterFunc(d.quiet, d.settle)
		return
	}
	d.timer.Reset(d.quiet)
}

func (d *resizeDebounce) settle() {
	d.mu.Lock()
	w, h, stopped := d.w, d.h, d.stopped
	events, burst := d.events, time.Since(d.first)
	d.events = 0
	d.mu.Unlock()
	if stopped {
		return
	}
	markResize("resize.settle", "w", w, "h", h, "events", events, "ms", float64(burst)/float64(time.Millisecond))
	d.apply(w, h)
}

func (d *resizeDebounce) Stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = true
	if d.timer != nil {
		d.timer.Stop()
	}
}
