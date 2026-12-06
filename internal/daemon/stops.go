package daemon

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

type stopper struct {
	sigs  chan os.Signal
	asks  chan struct{}
	armed chan armedStop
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

func (s *stopper) ask() {
	select {
	case s.asks <- struct{}{}:
	default:
	}
}

func (s *stopper) run() {
	var a armedStop
	select {
	case sig := <-s.sigs:
		dieBy(sig)
		return
	case a = <-s.armed:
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
