package daemon

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

type stopper struct {
	sigs  chan os.Signal
	asks  chan struct{}
	armed chan armedStop

	mu        sync.Mutex
	interrupt context.CancelFunc
}

type armedStop struct {
	drain   func()
	cut     func()
	bound   time.Duration
	overdue func()
}

func catchStops() *stopper {
	s := &stopper{sigs: make(chan os.Signal, 4), asks: make(chan struct{}, 4), armed: make(chan armedStop)}
	signal.Notify(s.sigs, os.Interrupt, syscall.SIGTERM)
	go s.run()
	return s
}

func (s *stopper) arm(a armedStop) { s.armed <- a }

// interruptible hands a signal that lands before the drain is armed to the
// caller as a cancelled context, instead of ending the process at once, so
// the caller can close what it is writing and exit by the signal itself.
func (s *stopper) interruptible() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.interrupt = cancel
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		s.interrupt = nil
		s.mu.Unlock()
		cancel()
	}
}

func (s *stopper) interrupted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.interrupt == nil {
		return false
	}
	s.interrupt()
	return true
}

func (s *stopper) ask() {
	select {
	case s.asks <- struct{}{}:
	default:
	}
}

func (s *stopper) run() {
	var a armedStop
	for armed := false; !armed; {
		select {
		case sig := <-s.sigs:
			if !s.interrupted() {
				dieBy(sig)
				return
			}
		case a = <-s.armed:
			armed = true
		}
	}
	var overdue <-chan time.Time
	stops := 0
	for {
		select {
		case <-s.sigs:
		case <-s.asks:
		case <-overdue:
			a.overdue()
			return
		}
		stops++
		if stops == 1 {
			overdue = time.After(a.bound)
			a.drain()
			continue
		}
		a.cut()
	}
}
