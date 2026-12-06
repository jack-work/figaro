package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/boot"
)

// "still starting" was all a client said while its daemon waited ten seconds
// on a store lock someone else held. It names the holder, except when the
// holder is the daemon this client spawned, which is only starting.
func TestStartupActivityNamesAForeignStoreLockHolder(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	const spawned = 1
	if got := startupActivity(spawned); got != "still starting" {
		t.Fatalf("free lock: %q", got)
	}

	f, err := os.OpenFile(boot.StoreLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := boot.TryLockFile(f); err != nil {
		t.Fatal(err)
	}
	boot.RecordStoreLockOwner(f, boot.StoreLockAngelus)

	if got := startupActivity(os.Getpid()); got != "still starting" {
		t.Fatalf("lock held by the spawned daemon: %q", got)
	}
	got := startupActivity(spawned)
	if !strings.Contains(got, "store lock") || !strings.Contains(got, fmt.Sprintf("pid %d", os.Getpid())) {
		t.Fatalf("lock held by another process: %q, want the lock and pid %d named", got, os.Getpid())
	}
}

// A start copying the store says so, instead of "still starting", and no
// longer warns that an interruption costs arias: it is undone.
func TestStartupActivityNamesAMigrationInProgress(t *testing.T) {
	state := t.TempDir()
	t.Setenv("FIGARO_STATE_DIR", state)
	if err := os.WriteFile(filepath.Join(state, "migration.json"), []byte(`{"v":1,"id":"x","started":1765000000000,"committed":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := startupActivity(os.Getpid()); !strings.Contains(got, "migrating the store") || strings.Contains(got, "cost you") {
		t.Fatalf("during a migration: %q", got)
	}
}
