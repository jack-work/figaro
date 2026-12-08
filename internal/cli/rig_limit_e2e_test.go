//go:build unix

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestARigCommandThatHangsFailsAtItsLimitAndLeavesNothingBehind(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "grandchild")
	rig := &sendRig{t: t, bin: "/bin/sh", env: os.Environ(), limit: 2 * time.Second}
	started := time.Now()
	_, err := rig.cmd("-c", "sleep 300 & echo $! >"+pidfile+"; wait").Output()
	took := time.Since(started)
	if err == nil {
		t.Fatal("a command that never exits returned success")
	}
	if want := 2*time.Second + rigKillWait + 3*time.Second; took > want {
		t.Fatalf("the hung command held the test for %s, want at most %s", took, want)
	}
	raw, rerr := os.ReadFile(pidfile)
	if rerr != nil {
		t.Fatalf("the command never wrote its background pid: %v", rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if pid <= 0 {
		t.Fatalf("bad background pid %q", raw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		kerr := syscall.Kill(pid, 0)
		if errors.Is(kerr, syscall.ESRCH) {
			return
		}
		if st, ok := procState(pid); ok && st == "Z" {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the hung command's background child %d outlived the limit", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func procState(pid int) (string, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(string(raw[i+1:]))
	if len(f) == 0 {
		return "", false
	}
	return f[0], true
}
