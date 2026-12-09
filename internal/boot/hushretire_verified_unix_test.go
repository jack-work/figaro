//go:build !windows

package boot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
