package store

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func inTime[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("still waiting after 10 s: %s", what)
		panic("unreachable")
	}
}

// The first open of a figaro checks its channel, and every other open waits
// for that check. A check that panicked, with a turn above it that recovers,
// was never declared over, and the figaro could not be opened again.
func TestAChannelCheckThatPanicsIsOverForEverybodyWhoWaits(t *testing.T) {
	be, id, _ := twoArias(t)
	entered, goOn := make(chan struct{}), make(chan struct{})
	var checks atomic.Int32
	check := be.checkChannel
	be.checkChannel = func(node, channel string) error {
		if node == id && channel == chanIR && checks.Add(1) == 1 {
			close(entered)
			<-goOn
			panic("the check")
		}
		return check(node, channel)
	}
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = be.handle(id)
	}()
	inTime(t, "the check begins", entered)
	be.checkMu.Lock()
	running := be.checking[id+"\x00"+chanIR]
	be.checkMu.Unlock()
	second := make(chan error, 1)
	go func() {
		_, err := be.handle(id)
		second <- err
	}()
	close(goOn)

	if got := inTime(t, "the panic reaches the opener", panicked); got != "the check" {
		t.Errorf("the opener recovered %v, want its own panic", got)
	}
	inTime(t, "the check is declared over", running.done)
	if !errors.Is(running.err, errCheckPanicked) {
		t.Errorf("those who waited were told %v, want %v", running.err, errCheckPanicked)
	}
	if err := inTime(t, "a second open ends", second); err != nil && !errors.Is(err, errCheckPanicked) {
		t.Errorf("a second open: %v", err)
	}
	next := make(chan error, 1)
	go func() {
		_, err := be.handle(id)
		next <- err
	}()
	if err := inTime(t, "the next open", next); err != nil {
		t.Errorf("the next open: %v", err)
	}
	be.checkMu.Lock()
	left := len(be.checking)
	be.checkMu.Unlock()
	if left != 0 {
		t.Errorf("%d checks are still written down", left)
	}
}
