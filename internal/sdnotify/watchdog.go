package sdnotify

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

type Watchdog struct {
	Notifier *Notifier
	Every    time.Duration
	Timeout  time.Duration
	Probe    func(ctx context.Context) error

	stopping atomic.Bool
}

func (w *Watchdog) Stopping() { w.stopping.Store(true) }

func (w *Watchdog) Run(ctx context.Context) {
	if !w.Notifier.Active() || w.Every <= 0 {
		return
	}
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !w.stopping.Load() {
			if err := w.probe(ctx); err != nil {
				slog.Warn("watchdog: the endpoint did not answer status; no keep-alive sent", "err", err)
				continue
			}
		}
		_ = w.Notifier.Send("WATCHDOG=1")
	}
}

func (w *Watchdog) probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	return w.Probe(ctx)
}
