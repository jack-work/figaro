package boot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A daemon killed outright leaves its record; a later holder that writes
// none (flock(1) by hand) leaves that record in place, and the pid in it can
// be reused by any process. Maintenance signals the holder on record, so a
// process that started after the record is not it.
func TestAPidStartedAfterTheRecordIsNotTheHolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "arias")
	f, err := OpenStoreLock(StoreLockPathOf(root))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := TryLockFile(f); err != nil {
		t.Fatal(err)
	}
	stranger := exec.Command("sleep", "60")
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- stranger.Wait() }()
	t.Cleanup(func() {
		_ = stranger.Process.Kill()
		<-exited
	})
	if _, err := f.WriteAt([]byte(strconv.Itoa(stranger.Process.Pid)+"\n"), storeLockOwnerAt); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(f.Name(), past, past); err != nil {
		t.Fatal(err)
	}
	h := DescribeStoreLockHolder(f)
	if h.Pid != 0 || h.Angelus() || !strings.Contains(h.Who, "started after") {
		t.Fatalf("a reused pid reads as the holder: %+v", h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var notice bytes.Buffer
	if held, err := HoldStoreForMaintenance(ctx, root, "stamped-forks", &notice); !errors.Is(err, context.DeadlineExceeded) {
		if held != nil {
			held.Close()
		}
		t.Fatalf("want a wait that runs out, got %v", err)
	}
	select {
	case err := <-exited:
		t.Fatalf("the stranger was signalled: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
}
