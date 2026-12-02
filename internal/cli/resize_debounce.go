package cli

import (
	"sync"
	"time"
)

const resizeQuiet = 60 * time.Millisecond

type resizeDebounce struct {
	mu      sync.Mutex
	quiet   time.Duration
	apply   func(w, h int)
	timer   *time.Timer
	w, h    int
	stopped bool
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
	if d.timer == nil {
		d.timer = time.AfterFunc(d.quiet, d.settle)
		return
	}
	d.timer.Reset(d.quiet)
}

func (d *resizeDebounce) settle() {
	d.mu.Lock()
	w, h, stopped := d.w, d.h, d.stopped
	d.mu.Unlock()
	if stopped {
		return
	}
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
