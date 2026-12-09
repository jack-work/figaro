//go:build !windows

package boot

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jack-work/hush/managed"
)

func countPidOpens(t *testing.T) *atomic.Int64 {
	t.Helper()
	var opens atomic.Int64
	prev := openPidPath
	openPidPath = func(path string, mode int, perm uint32) (int, error) {
		opens.Add(1)
		return prev(path, mode, perm)
	}
	t.Cleanup(func() { openPidPath = prev })
	return &opens
}

func TestAStartWaitsOnTheFileItVerifiedNotOnWhateverNowHoldsThePath(t *testing.T) {
	shortRetireWait(t)
	base := shortTempDir(t)
	oldDir, newDir := filepath.Join(base, "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	pidPath := filepath.Join(oldDir, "agent.pid")
	swap := func() {
		np := filepath.Join(base, "newagent.pid")
		f, err := os.OpenFile(np, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { f.Close() })
		syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		f.WriteString("424242")
		if err := os.Rename(np, pidPath); err != nil {
			t.Error(err)
		}
	}
	old.hook.Store(&swap)
	isolatedClaim(t, oldDir)
	opens := countPidOpens(t)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("the start waited on whatever took the pid path after the old agent exited (calls %d): %v", calls, err)
	}
	if n := opens.Load(); n != 1 {
		t.Fatalf("the pid path was opened %d times in a start that went on; one open is the check", n)
	}
}

func TestASecondStartThatFindsANewAgentHoldingTheOldDirRefuses(t *testing.T) {
	shortRetireWait(t)
	base := shortTempDir(t)
	oldDir, newDir := filepath.Join(base, "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	pidPath := filepath.Join(oldDir, "agent.pid")
	swap := func() {
		np := filepath.Join(base, "newagent.pid")
		f, err := os.OpenFile(np, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { f.Close() })
		syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		os.Rename(np, pidPath)
	}
	old.hook.Store(&swap)
	isolatedClaim(t, oldDir)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("the first start did not go on (calls %d): %v", calls, err)
	}
	if err := ClaimHushAgent(managed.ModeEmbedded, oldDir); err != nil {
		t.Fatal(err)
	}
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err == nil || calls != 1 {
		t.Fatalf("a second start went on over an agent that holds the old dir (calls %d): %v", calls, err)
	}
	if _, err := os.Stat(HushClaimPath()); err != nil {
		t.Fatalf("the claim was dropped while a live agent holds the old dir: %v", err)
	}
}
