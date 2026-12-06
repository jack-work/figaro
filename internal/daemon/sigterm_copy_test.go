//go:build linux

package daemon

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/migration"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

func TestSIGTERMDuringCopyHelper(t *testing.T) {
	marker := os.Getenv("SIGTERM_COPY_HELPER")
	if marker == "" {
		t.Skip("child half of TestASIGTERMDuringTheCopyEndsTheStartByTheSignal")
	}
	prepareMigration = func(ctx context.Context, o migration.Options) (migration.Result, error) {
		report := o.Progress
		var once sync.Once
		o.Progress = func(stage string, n int64) {
			report(stage, n)
			if stage == "copying" {
				once.Do(func() {
					_ = os.WriteFile(marker, nil, 0o600)
					<-ctx.Done()
				})
			}
		}
		return migration.Prepare(ctx, o)
	}
	Run()
	os.Exit(0)
}

// A stop or a stalled start's SIGTERM during the copy must end the process
// by the signal: the copy is left for the next start's recovery and nothing
// is recorded, so Restart=on-failure retries a stall. A start that instead
// refused (exit 78) would never be retried.
func TestASIGTERMDuringTheCopyEndsTheStartByTheSignal(t *testing.T) {
	dir := t.TempDir()
	state, config, run, home := filepath.Join(dir, "state"), filepath.Join(dir, "config"), filepath.Join(dir, "run"), filepath.Join(dir, "home")
	for _, d := range []string{config, run, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(state, "arias")
	storetest.Conversation(t, live, 2)
	storetest.Generation(t, live, 2)
	if _, err := store.RunRepairs(live, nil); err != nil {
		t.Fatal(err)
	}
	before := storetest.Print(t, live)
	marker := filepath.Join(dir, "copying")

	cmd := exec.Command(os.Args[0], "-test.run=^TestSIGTERMDuringCopyHelper$", "-test.count=1")
	cmd.Env = []string{
		"SIGTERM_COPY_HELPER=" + marker, "PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"FIGARO_STATE_DIR=" + state, "FIGARO_CONFIG_DIR=" + config, "FIGARO_RUNTIME_DIR=" + run,
		"FIGARO_CACHE_DIR=" + filepath.Join(dir, "cache"), "FIGARO_NO_SELF_SPAWN=1",
	}
	out := &strings.Builder{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the start ended before it copied: %v\n%s", err, out)
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("the start never reached the copy:\n%s", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("the start ended with %v, want death by SIGTERM:\n%s", err, out)
		}
		ws, ok := exit.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			t.Fatalf("the start ended with %v, want death by SIGTERM:\n%s", err, out)
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the start never ended after SIGTERM:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(state, "refused.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a stopped copy was recorded as a refusal: %v", err)
	}
	if after := storetest.Print(t, live); !maps.Equal(before, after) {
		t.Fatalf("the stopped start changed the live store:\nbefore %v\nafter  %v", before, after)
	}
}
