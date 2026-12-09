//go:build !windows

package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

var foldPoints = []string{"started", "materialize", "row", "rows", "husk", "cursors", "collected", "reconciled", "retained", "recorded"}

func TestFoldKillChild(t *testing.T) {
	dir := os.Getenv("FOLD_KILL_STORE")
	if dir == "" {
		t.Skip("child half of TestTheFoldResumesAfterAKillAtEveryCommitPoint")
	}
	point := os.Getenv("FOLD_KILL_AT")
	at, _ := strconv.Atoi(os.Getenv("FOLD_KILL_NTH"))
	var seen atomic.Int64
	b, err := runOpenStepsWatched(dir, legacySegment, "", func(p string) {
		if name, _, _ := strings.Cut(p, ":"); name == point {
			if seen.Add(1) == int64(at) {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	os.Exit(3)
}

func killFoldAt(t *testing.T, dir, point string, nth int) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestFoldKillChild$")
	cmd.Env = append(os.Environ(), "FOLD_KILL_STORE="+dir, "FOLD_KILL_AT="+point, "FOLD_KILL_NTH="+strconv.Itoa(nth))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the fold child at %s #%d: %v\n%s", point, nth, err, out)
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
		return true
	}
	if exit.ExitCode() == 3 {
		return false
	}
	t.Fatalf("the fold child at %s #%d failed: %v\n%s", point, nth, err, out)
	return false
}

func TestTheFoldResumesAfterAKillAtEveryCommitPoint(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the test binary")
	}
	base := t.TempDir()
	fx := buildLegacyStore(t, base)
	for _, point := range foldPoints {
		for _, nth := range []int{1, 2} {
			t.Run(point+"/"+strconv.Itoa(nth), func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "s")
				copyTree(t, base, dir)
				if !killFoldAt(t, dir, point, nth) {
					t.Skipf("the fold does not reach %s %d times", point, nth)
				}
				done := map[string]bool{}
				ents, _ := os.ReadDir(filepath.Join(dir, "_librettos", "fold", "rows"))
				for _, e := range ents {
					done[e.Name()] = true
				}
				var mu sync.Mutex
				var redone []string
				b, err := runOpenStepsWatched(dir, legacySegment, "", func(p string) {
					if id, ok := strings.CutPrefix(p, "materialize:"); ok && done[id] {
						mu.Lock()
						redone = append(redone, id)
						mu.Unlock()
					}
				})
				if err != nil {
					t.Fatalf("the store does not open after a kill at %s #%d: %v", point, nth, err)
				}
				defer b.Close()
				if len(redone) > 0 {
					t.Fatalf("a resumed fold read again the arias it had finished: %v", redone)
				}
				f := fx
				f.dir = dir
				requireFolded(t, f, b)
				if _, err := os.Stat(filepath.Join(dir, "_librettos", "fold")); !os.IsNotExist(err) {
					t.Fatalf("the fold's resume marks outlived the fold: %v", err)
				}
			})
		}
	}
}
