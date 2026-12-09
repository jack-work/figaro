//go:build !windows

package boot

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestAPidFileWhoseOwnerChangesBetweenTheCheckAndTheOpenIsRefused(t *testing.T) {
	dir := shortTempDir(t)
	path := filepath.Join(dir, "agent.pid")
	if err := os.WriteFile(path, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	own := ownUID
	ownUID = func() int {
		if calls.Add(1) == 1 {
			return os.Getuid()
		}
		return os.Getuid() + 7
	}
	t.Cleanup(func() { ownUID = own })
	f, err := openPidFile(path, false)
	if err == nil {
		f.Close()
		t.Fatal("a pid file whose owner is not ours once opened was returned")
	}
	if !errors.Is(err, errNotOurPidFile) {
		t.Fatalf("refused for the wrong reason: %v", err)
	}
	if calls.Load() < 2 {
		t.Fatal("the owner was not checked again on the opened file")
	}
}
