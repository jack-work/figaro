//go:build unix

package sdnotify

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheWatchdogPingsOnlyWhenTheProbeAnswers(t *testing.T) {
	n, m := listenManager(t)
	var healthy atomic.Bool
	healthy.Store(true)
	var probes atomic.Int64
	w := &Watchdog{Notifier: n, Every: 20 * time.Millisecond, Timeout: 50 * time.Millisecond, Probe: func(ctx context.Context) error {
		probes.Add(1)
		if healthy.Load() {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	if msg := m.next(t, time.Second); msg != "WATCHDOG=1" {
		t.Fatalf("got %q", msg)
	}
	healthy.Store(false)
	m.quiet(120 * time.Millisecond)
	before := probes.Load()
	if got := m.quiet(300 * time.Millisecond); len(got) > 0 {
		t.Fatalf("pinged while the probe hung: %q", got)
	}
	if probes.Load() == before {
		t.Fatal("stopped probing instead of probing and staying silent")
	}
	healthy.Store(true)
	if msg := m.next(t, time.Second); msg != "WATCHDOG=1" {
		t.Fatalf("got %q", msg)
	}
}

func TestAStoppingDaemonIsKeptAliveWithoutProbing(t *testing.T) {
	n, m := listenManager(t)
	var probes atomic.Int64
	w := &Watchdog{Notifier: n, Every: 20 * time.Millisecond, Timeout: 50 * time.Millisecond, Probe: func(context.Context) error {
		probes.Add(1)
		return errors.New("the seal closed the endpoint")
	}}
	w.Stopping()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	for range 3 {
		if msg := m.next(t, time.Second); msg != "WATCHDOG=1" {
			t.Fatalf("got %q", msg)
		}
	}
	if probes.Load() != 0 {
		t.Fatalf("probed a sealed endpoint %d times", probes.Load())
	}
}
