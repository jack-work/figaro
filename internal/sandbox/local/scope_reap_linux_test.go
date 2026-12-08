//go:build linux

package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/figaro/internal/toolcgroup"
)

func cgroupTree(t *testing.T) *toolcgroup.Tree {
	t.Helper()
	own, err := toolcgroup.ProcCgroupOf(os.Getpid())
	if err != nil {
		t.Skipf("no unified cgroup: %v", err)
	}
	root := filepath.Join(own, fmt.Sprintf("reaptest-%d-%d", os.Getpid(), time.Now().UnixNano()))
	dir := filepath.Join(toolcgroup.Mount, root)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("this test's cgroup is not delegated: %v", err)
	}
	t.Cleanup(func() {
		subs, _ := filepath.Glob(filepath.Join(dir, "tools-*"))
		for _, sub := range subs {
			os.WriteFile(filepath.Join(sub, "cgroup.kill"), []byte("1"), 0o644)
			for range 50 {
				if os.Remove(sub) == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		os.Remove(dir)
	})
	return toolcgroup.At(toolcgroup.Mount, root, toolcgroup.NewRegistry(), toolcgroup.Limits{})
}

func pidIn(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if raw, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(raw)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was never written", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func gone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || strings.Contains(string(raw), ") Z ") {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func strays(t *testing.T, host *Host, scope string) (orphan, escapee int) {
	t.Helper()
	dir := t.TempDir()
	box, err := Provider{Host: host}.Open(context.Background(), sandbox.Spec{Figaro: scope, Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	cmd := fmt.Sprintf("sleep 300 >/dev/null 2>&1 & echo $! > %q; setsid sleep 300 >/dev/null 2>&1 & echo $! > %q",
		filepath.Join(dir, "orphan"), filepath.Join(dir, "escapee"))
	sess, err := box.Sessions().Start(sandbox.ExecRequest{Command: cmd})
	if err != nil {
		t.Fatal(err)
	}
	orphan, escapee = pidIn(t, filepath.Join(dir, "orphan")), pidIn(t, filepath.Join(dir, "escapee"))
	select {
	case <-sess.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the session's leader did not exit")
	}
	if gone(orphan, 100*time.Millisecond) || gone(escapee, 100*time.Millisecond) {
		t.Fatal("canary: a stray is gone before the scope was reaped")
	}
	return orphan, escapee
}

func TestReapingAScopeEndsItsOrphansAndEscapeesInItsCgroup(t *testing.T) {
	host := NewHost(DefaultTTL)
	host.Tools = cgroupTree(t)
	orphan, escapee := strays(t, host, "aria-a")
	other := NewHost(DefaultTTL)
	other.Tools = host.Tools
	bystander, _ := strays(t, other, "aria-b")
	host.KillScope("aria-a")
	if !gone(orphan, 5*time.Second) {
		t.Errorf("the orphan %d of an exited leader outlived the reap", orphan)
	}
	if !gone(escapee, 5*time.Second) {
		t.Errorf("the setsid escapee %d outlived the reap", escapee)
	}
	if gone(bystander, 200*time.Millisecond) {
		t.Errorf("another scope's process %d died with this one", bystander)
	}
}

func TestReapingAScopeWithoutACgroupSaysItCouldNotReachWhatLeftItsGroup(t *testing.T) {
	host := NewHost(DefaultTTL)
	if _, contained := host.KillScope("never-ran"); !contained {
		t.Error("a scope that never ran anything was reported as maybe leaving processes behind")
	}
	strays(t, host, "aria-a")
	if _, contained := host.KillScope("aria-a"); contained {
		t.Error("a reap with no cgroup, after the scope ran, claimed to have ended everything it started")
	}
	if _, contained := host.KillScope("aria-a"); !contained {
		t.Error("a second reap, with nothing run since the first, was reported as maybe leaving processes behind")
	}
}

func TestReapingAScopeInACgroupSaysEverythingEnded(t *testing.T) {
	host := NewHost(DefaultTTL)
	host.Tools = cgroupTree(t)
	strays(t, host, "aria-a")
	if _, contained := host.KillScope("aria-a"); !contained {
		t.Error("a reap through the scope's cgroup did not report everything ended")
	}
}

func TestAReapByARestartedHostEndsWhatTheEarlierHostLeftInTheScopesCgroup(t *testing.T) {
	first := NewHost(DefaultTTL)
	first.Tools = cgroupTree(t)
	orphan, escapee := strays(t, first, "aria-a")
	second := NewHost(DefaultTTL)
	second.Tools = first.Tools
	if _, contained := second.KillScope("aria-a"); !contained {
		t.Error("a reap that killed the scope's cgroup did not report everything ended")
	}
	if !gone(orphan, 3*time.Second) {
		t.Errorf("the orphan %d an earlier host left in the scope's cgroup outlived the reap", orphan)
	}
	if !gone(escapee, 3*time.Second) {
		t.Errorf("the setsid escapee %d an earlier host left in the scope's cgroup outlived the reap", escapee)
	}
}

func TestAScopeRunsToolsAgainAfterItsCgroupWasKilled(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%v", restarted), func(t *testing.T) {
			host := NewHost(DefaultTTL)
			host.Tools = cgroupTree(t)
			dir := t.TempDir()
			box, err := Provider{Host: host}.Open(context.Background(), sandbox.Spec{Figaro: "aria-x", Workspace: dir})
			if err != nil {
				t.Fatal(err)
			}
			for round := range 3 {
				p, err := box.Exec(context.Background(), sandbox.ExecRequest{Command: fmt.Sprintf("echo round-%d", round)})
				if err != nil {
					t.Fatal(err)
				}
				if res := p.Wait(); res.ExitCode != 0 {
					t.Fatalf("round %d after the scope's cgroup was killed exited %d", round, res.ExitCode)
				}
				host.KillScope("aria-x")
				if restarted {
					tools := host.Tools
					host = NewHost(DefaultTTL)
					host.Tools = tools
					if box, err = (Provider{Host: host}).Open(context.Background(), sandbox.Spec{Figaro: "aria-x", Workspace: dir}); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestAHostRemembersNoScopeItHasEnded(t *testing.T) {
	for _, cgroup := range []bool{false, true} {
		t.Run(fmt.Sprintf("cgroup=%v", cgroup), func(t *testing.T) {
			host := NewHost(DefaultTTL)
			if cgroup {
				host.Tools = cgroupTree(t)
			}
			for i := range 20 {
				scope := fmt.Sprintf("exec-%d", i)
				box, err := Provider{Host: host}.Open(context.Background(), sandbox.Spec{Figaro: scope, Workspace: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				p, err := box.Exec(context.Background(), sandbox.ExecRequest{Command: "true"})
				if err != nil {
					t.Fatal(err)
				}
				p.Wait()
				if i%2 == 0 {
					host.KillScope(scope)
				} else {
					host.Forget(scope)
				}
			}
			host.mu.Lock()
			n := len(host.ran)
			host.mu.Unlock()
			if n != 0 {
				t.Fatalf("the host remembers %d of 20 ended scopes", n)
			}
		})
	}
}
