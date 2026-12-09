//go:build !windows

package boot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestARefusalAfterTheShutdownNamesThePidOfTheFileItVerified(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, false, false)
	pidPath := filepath.Join(oldDir, "agent.pid")
	swap := func() {
		os.Rename(pidPath, pidPath+".kept")
		os.WriteFile(pidPath, []byte("999999"), 0o600)
	}
	old.hook.Store(&swap)
	isolatedClaim(t, oldDir)
	err := ensureStarted(context.Background(), func() error { return nil }, true, newDir)
	if err == nil {
		t.Fatal("an old agent that accepted the shutdown and kept its lock did not refuse the start")
	}
	if want := fmt.Sprintf("(pid %d)", os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal does not name the pid of the file it verified, %s: %v", want, err)
	}
	if strings.Contains(err.Error(), "999999") {
		t.Fatalf("the refusal named the pid of a file that was swapped in after the check: %v", err)
	}
}

func swapPidPathAfterTheOpen(t *testing.T, pidPath string) {
	t.Helper()
	prev := openPidPath
	var once atomic.Bool
	openPidPath = func(path string, mode int, perm uint32) (int, error) {
		fd, err := prev(path, mode, perm)
		if err == nil && path == pidPath && once.CompareAndSwap(false, true) {
			os.Rename(pidPath, pidPath+".kept")
			os.WriteFile(pidPath, []byte("999999"), 0o600)
		}
		return fd, err
	}
	t.Cleanup(func() { openPidPath = prev })
}

func requireRefusalNamesPid(t *testing.T, err error, pid int) {
	t.Helper()
	if err == nil {
		t.Fatal("the start was not refused")
	}
	if want := fmt.Sprintf("(pid %d)", pid); !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal does not name the pid of the file it verified, %s: %v", want, err)
	}
	if strings.Contains(err.Error(), "999999") {
		t.Fatalf("the refusal named the pid of a file swapped in after the check: %v", err)
	}
}

func TestARefusedShutdownNamesThePidOfTheFileTheStartVerified(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	old.refuse.Store(true)
	swapPidPathAfterTheOpen(t, filepath.Join(oldDir, "agent.pid"))
	isolatedClaim(t, oldDir)
	err := ensureStarted(context.Background(), func() error { return nil }, true, newDir)
	requireRefusalNamesPid(t, err, os.Getpid())
}

func TestAHeldLockAfterARefusedDialNamesThePidOfTheFileTheStartVerified(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	holdOldAgentLockWithNoSocket(t, oldDir)
	swapPidPathAfterTheOpen(t, filepath.Join(oldDir, "agent.pid"))
	isolatedClaim(t, oldDir)
	err := ensureStarted(context.Background(), func() error { return nil }, true, newDir)
	requireRefusalNamesPid(t, err, os.Getpid())
	if !strings.Contains(err.Error(), "still alive") {
		t.Fatalf("not the refused-dial refusal: %v", err)
	}
}
