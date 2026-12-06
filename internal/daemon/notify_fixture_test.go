package daemon

import (
	"context"
	"time"

	"github.com/jack-work/figaro/internal/progress"
	"github.com/jack-work/figaro/internal/sdnotify"
)

const fixtureEnv = "NOTIFY_FIXTURE"

func runNotifyFixture(kind string) {
	sd := tellManager(sdnotify.TakeEnv(), 200*time.Millisecond, 2*time.Second)
	progress.Enter("copying")
	switch kind {
	case "progressing":
		for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
			progress.Bump(1)
			time.Sleep(50 * time.Millisecond)
		}
	case "frozen":
		for end := time.Now().Add(time.Second); time.Now().Before(end); {
			progress.Bump(1)
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(time.Hour)
	}
	wedged := time.Now().Add(3 * time.Second)
	sd.serving(func(ctx context.Context) error {
		if kind == "wedges" && time.Now().After(wedged) {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	time.Sleep(time.Hour)
}
