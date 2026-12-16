package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hushconfig "github.com/jack-work/hush/config"
	"github.com/jack-work/hush/managed"

	"github.com/jack-work/figaro/internal/boot"
)

// At least three ticks per lifetime, so one lands inside the renewal margin
// (two intervals) before the deadline, including at the short TTLs tests use.
func TestHushKeepAliveIntervalLeavesATickBeforeTheDeadline(t *testing.T) {
	for _, ttl := range []time.Duration{3 * time.Second, 6 * time.Second, 2 * time.Minute, 15 * time.Minute, 24 * time.Hour} {
		iv := hushKeepAliveInterval(ttl)
		if iv <= 0 || iv > 5*time.Minute {
			t.Errorf("ttl %v: interval %v", ttl, iv)
		}
		if iv > ttl/3 && ttl >= 3*time.Second {
			t.Errorf("ttl %v: interval %v leaves fewer than three ticks per lifetime", ttl, iv)
		}
	}
}

// A daemon told to stop while its first hush start is in flight still lets
// that start finish (the shutdown join waits on it) and then exits. The claim
// must be on disk when the hook returns, or `figaro stop` finds no claim and
// the agent outlives the daemon until its TTL.
var hushHookRows = []struct {
	name     string
	shutdown bool
}{
	{name: "the daemon is serving", shutdown: false},
	{name: "the daemon is shutting down", shutdown: true},
}

func TestTheHushClaimIsOnDiskWhenTheHushHookReturns(t *testing.T) {
	for _, row := range hushHookRows {
		t.Run(row.name, func(t *testing.T) {
			runtimeDir := t.TempDir()
			hushDir := t.TempDir()
			t.Setenv("FIGARO_RUNTIME_DIR", runtimeDir)
			h, err := managed.New(managed.Options{
				AppName: "figaro-test-hush-claim",
				Mode:    managed.ModeEmbedded,
				Dirs: &hushconfig.Dirs{
					ConfigDir:  filepath.Join(hushDir, "config"),
					StateDir:   filepath.Join(hushDir, "state"),
					RuntimeDir: filepath.Join(hushDir, "run"),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if row.shutdown {
				cancel()
			}

			claimPath := boot.HushClaimPath()
			wantSock := boot.HushAgentSocket(filepath.Join(hushDir, "run"))
			type started struct {
				claimed bool
				claim   string
				err     error
			}
			starts := make(chan started, 1)
			claimThenKeepHushAlive(ctx, func(_ context.Context, _ *managed.Hush, claimed bool) {
				raw, err := os.ReadFile(claimPath)
				starts <- started{claimed: claimed, claim: strings.TrimSpace(string(raw)), err: err}
			})(h)
			raw, readErr := os.ReadFile(claimPath)
			got := <-starts

			if readErr != nil {
				t.Fatalf("no claim when the hook returned: %v", readErr)
			}
			if claim := strings.TrimSpace(string(raw)); claim != wantSock {
				t.Fatalf("claim names %q, want %q", claim, wantSock)
			}
			if got.err != nil {
				t.Fatalf("no claim when keep-alive started: %v", got.err)
			}
			if !got.claimed || got.claim != wantSock {
				t.Fatalf("keep-alive started with claimed=%v and claim %q, want true and %q", got.claimed, got.claim, wantSock)
			}
		})
	}
}
