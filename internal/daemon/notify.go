package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/progress"
	"github.com/jack-work/figaro/internal/sdnotify"
)

const (
	startSample     = 5 * time.Second
	startExtend     = 60 * time.Second
	watchdogTimeout = 10 * time.Second
	startLogEvery   = 30 * time.Second
)

type manager struct {
	n         *sdnotify.Notifier
	ready     chan struct{}
	beatDone  chan struct{}
	readyOnce sync.Once

	mu      sync.Mutex
	dog     *sdnotify.Watchdog
	stopped bool
}

func tellManager(n *sdnotify.Notifier, every, extend time.Duration) *manager {
	m := &manager{n: n, ready: make(chan struct{}), beatDone: make(chan struct{})}
	go func() {
		defer close(m.beatDone)
		sdnotify.Start{Notifier: n, Every: every, Extend: extend, Progress: progress.Sample,
			LogEvery: startLogEvery, Log: logStart}.Beat(m.ready)
	}()
	return m
}

func logStart(stage string, n int64, moving bool) {
	if moving {
		slog.Info("angelus start", "stage", stage, "progress", n)
		return
	}
	slog.Warn("angelus start has not moved", "stage", stage, "progress", n, "for", startLogEvery)
}

func (m *manager) serving(probe func(context.Context) error) {
	m.readyOnce.Do(func() {
		close(m.ready)
		<-m.beatDone
		if err := m.n.SendAndWait("READY=1", "STATUS=serving"); err != nil {
			slog.Warn("could not tell the service manager the daemon is ready", "err", err)
		}
		every := m.n.Watchdog() / 4
		if every <= 0 {
			return
		}
		dog := &sdnotify.Watchdog{Notifier: m.n, Every: every, Timeout: watchdogTimeout, Probe: probe}
		m.mu.Lock()
		m.dog = dog
		if m.stopped {
			dog.Stopping()
		}
		m.mu.Unlock()
		go dog.Run(context.Background())
	})
}

func (m *manager) stopping() {
	m.mu.Lock()
	m.stopped = true
	if m.dog != nil {
		m.dog.Stopping()
	}
	m.mu.Unlock()
	_ = m.n.Send("STOPPING=1", "STATUS=draining")
}

func (m *manager) lockWaitStatus() func(string) {
	if !m.n.Active() {
		return nil
	}
	return func(s string) {
		progress.Enter(s)
		if err := m.n.Send("STATUS=" + s); err != nil {
			slog.Warn("service manager status", "err", err)
		}
	}
}

const exitStoreHeldElsewhere = 75

func (m *manager) storeHeldExit() int {
	if !m.n.Active() {
		return 0
	}
	return exitStoreHeldElsewhere
}
