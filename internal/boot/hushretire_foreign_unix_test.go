//go:build !windows

package boot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestAForeignOldAgentWithANonRegularPidPathIsLeftAloneWithoutOpeningAnything(t *testing.T) {
	for _, kind := range []string{"fifo", "symlink", "directory", "socket"} {
		t.Run(kind, func(t *testing.T) {
			shortRetireWait(t)
			oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
			old := startOldAgent(t, oldDir, true, false)
			os.Remove(filepath.Join(oldDir, "agent.pid"))
			makePidPathOfKind(t, oldDir, kind)
			isolatedClaim(t, oldDir)
			own := expectedPeerUID
			expectedPeerUID = func() int { return os.Getuid() + 1 }
			t.Cleanup(func() { expectedPeerUID = own })
			opens := countPidOpens(t)
			calls := 0
			if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
				t.Fatalf("a foreign agent with a %s at its pid path stopped the start (calls %d): %v", kind, calls, err)
			}
			if ops := old.received(); len(ops) != 0 {
				t.Fatalf("a foreign agent was sent %v", ops)
			}
			if n := opens.Load(); n != 0 {
				t.Fatalf("the pid path of a foreign agent was opened %d times", n)
			}
		})
	}
}
