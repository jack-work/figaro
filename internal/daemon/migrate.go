package daemon

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jack-work/figaro/internal/activation"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/migration"
	"github.com/jack-work/figaro/internal/progress"
)

// prepareStore runs before the backend opens. A SIGTERM here discards the
// copy and the process dies by the signal: a stop needs nothing more, and a
// start timeout is retried by Restart=on-failure.
func prepareStore(sockets *activation.Sockets, loaded *config.Loaded) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := migration.Prepare(ctx, migration.Options{
		State:       boot.StateDir(),
		Revision:    boot.BuildRevision(),
		Release:     boot.BuildRelease(),
		SegmentSize: loaded.SegmentSize(),
		Progress:    startProgress(),
	})
	if ctx.Err() != nil {
		slog.Warn("angelus stopped before it served; the store is as the last build left it", "err", err)
		stop()
		exitBySignal(syscall.SIGTERM)
	}
	if err != nil {
		failStart(sockets, exitRefusedStart, err)
	}
	if res.Record != nil {
		slog.Info("store migrated on a copy", "id", res.Record.ID, "method", res.Record.Method,
			"steps", res.Record.Steps, "bytes", res.Bytes, "files", res.Files,
			"copy_ms", res.Copy.Milliseconds(), "steps_ms", res.Steps.Milliseconds())
	}
}

func startProgress() func(string, int64) {
	var mu sync.Mutex
	last := ""
	return func(stage string, n int64) {
		mu.Lock()
		defer mu.Unlock()
		if stage != last {
			last = stage
			progress.Enter("migrating the store: " + stage)
			slog.Info("angelus start", "stage", stage)
		}
		progress.Bump(n)
	}
}

func pruneAfterReady(ctx context.Context, ready <-chan struct{}) {
	select {
	case <-ready:
	case <-ctx.Done():
		return
	}
	if err := migration.Prune(ctx, boot.StateDir(), time.Now()); err != nil && ctx.Err() == nil {
		slog.Warn("arias.prev prune", "err", err)
	}
}
