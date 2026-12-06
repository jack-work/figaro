//go:build !windows

package migration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

func TestCrashHelper(t *testing.T) {
	state := os.Getenv("MIGRATION_CRASH_STATE")
	if state == "" {
		t.Skip("child half of TestCrashAtEveryCommitPoint")
	}
	point := os.Getenv("MIGRATION_CRASH_AT")
	kill := func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	opt := options(state)
	opt.Method, opt.Swap = os.Getenv("MIGRATION_METHOD"), os.Getenv("MIGRATION_SWAP")
	var files atomic.Int64
	opt.Hooks.At = func(p string) {
		if p == "copy-file" {
			if point == p && files.Add(1) == 3 {
				kill()
			}
			return
		}
		if p == point {
			kill()
		}
	}
	opt.Hooks.AfterSteps = func(b *store.XwalBackend) error {
		if point != "mid-step" {
			return nil
		}
		for _, id := range b.Store().MatchID("", 10) {
			_, _ = b.ApplyForm(id, storetest.Set("brief", "half a step"))
		}
		kill()
		return nil
	}
	if _, err := Prepare(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	os.Exit(3)
}

var (
	beforeCommit = []string{"intent", "copy-file", "copied", "mid-step", "synced", "swap-1", "swap-2", "swapped"}
	afterCommit  = []string{"committed", "prev-dropped", "prev-moved", "retired", "id-removed"}
)

type layout struct {
	name, method, base string
	subvolume          bool
}

func layouts(t *testing.T) []layout {
	out := []layout{{name: "reflink", method: methodReflink}, {name: "copy", method: methodCopy}}
	if runtime.GOOS == "linux" {
		if probe := t.TempDir(); createSubvolume(probe, "sv") == nil {
			out = append(out, layout{name: "snapshot", method: methodSnapshot, subvolume: true})
		} else {
			t.Log("no unprivileged btrfs subvolume here: the snapshot path is not run")
		}
		if fi, err := os.Stat("/dev/shm"); err == nil && fi.IsDir() {
			out = append(out, layout{name: "copy-tmpfs", method: methodCopy, base: "/dev/shm"})
		}
	}
	return out
}

// Kills the start at every point of the protocol, under each copy method and
// each swap primitive. Before the commit marker the next start finds the old
// store byte-identical and no copy, and then migrates from it; after the
// marker it finds the migrated store and finishes the cleanup.
func TestCrashAtEveryCommitPoint(t *testing.T) {
	for _, l := range layouts(t) {
		for _, swap := range []string{nativeSwap, swapTwoRename} {
			for _, point := range slices.Concat(beforeCommit, afterCommit) {
				if (point == "swap-1" || point == "swap-2") && swap != swapTwoRename {
					continue
				}
				if point == "copy-file" && l.method == methodSnapshot {
					continue
				}
				t.Run(l.name+"/"+swap+"/"+point, func(t *testing.T) {
					t.Parallel()
					crashAt(t, l, swap, point)
				})
			}
		}
	}
}

func crashAt(t *testing.T, l layout, swap, point string) {
	state := t.TempDir()
	if l.base != "" {
		var err error
		if state, err = os.MkdirTemp(l.base, "su-l3-crash-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(state) })
	}
	if l.subvolume {
		if err := createSubvolume(state, liveName); err != nil {
			t.Fatal(err)
		}
	}
	before := pendingStore(t, state)
	d := dirs{state}
	writeFile(t, filepath.Join(d.prev(), "from-an-earlier-migration"), "p")
	writeFile(t, filepath.Join(d.prev(), retiredName), "1\n")

	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "MIGRATION_CRASH_STATE="+state, "MIGRATION_CRASH_AT="+point,
		"MIGRATION_METHOD="+l.method, "MIGRATION_SWAP="+swap)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the start was not killed at %s (%v):\n%s", point, err, tail(out))
	}

	if err := recoverAttempt(d, nil, func(string) {}, func(int64) {}); err != nil {
		t.Fatalf("recovery after a kill at %s: %v", point, err)
	}
	if slices.Contains(beforeCommit, point) {
		requireOld(t, state, before)
		if !onDisk(t, filepath.Join(d.prev(), "from-an-earlier-migration")) {
			t.Fatal("an uncommitted attempt touched arias.prev")
		}
		prepare(t, options(state))
	}
	requireMigrated(t, state)
	prev := storetest.Print(t, d.prev())
	if _, ok := prev[retiredName]; !ok {
		t.Fatal("arias.prev has no retirement stamp")
	}
	delete(prev, retiredName)
	if diff := diffPrint(before, prev); diff != "" {
		t.Fatalf("arias.prev is not the old store:\n%s", diff)
	}
	drops, _ := filepath.Glob(filepath.Join(state, dropPrefix+"*"))
	if len(drops) != 1 || !onDisk(t, filepath.Join(drops[0], "from-an-earlier-migration")) {
		t.Fatalf("the earlier arias.prev is not waiting for the pruner: %v", drops)
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(readString(t, filepath.Join(d.prev(), retiredName))), 10, 64); err != nil || ms <= 1 {
		t.Fatalf("arias.prev kept the earlier stamp (%d, %v)", ms, err)
	}
}

func readString(t testing.TB, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func tail(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.Join(lines[max(0, len(lines)-15):], "\n")
}

// Only an error a step raised is recorded as deterministic (carry 5): the
// copy failing on something it cannot copy is retried at the next start.
func TestACopyFailureIsRetriedNotRecorded(t *testing.T) {
	state := t.TempDir()
	before := pendingStore(t, state)
	fifo := filepath.Join(state, liveName, "a-fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	before["a-fifo"] = storetest.Print(t, filepath.Join(state, liveName))["a-fifo"]
	opt := options(state)
	opt.Method = methodCopy
	_, err := Prepare(context.Background(), opt)
	if err == nil || errors.As(err, new(*Refusal)) {
		t.Fatalf("Prepare = %v, want a plain error", err)
	}
	if onDisk(t, filepath.Join(state, refusedName)) {
		t.Fatal("a copy failure was recorded as a step refusal")
	}
	requireOld(t, state, before)
}
