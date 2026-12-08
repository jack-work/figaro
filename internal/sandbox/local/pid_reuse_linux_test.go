//go:build linux

package local

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
)

func reusedPidRead(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(raw)) != "" {
			n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err == nil {
				return n
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never written", path)
	return 0
}

func exitedLeader(t *testing.T, host *Host, scope string) (sandbox.Sessions, sandbox.Session, int) {
	t.Helper()
	dir := t.TempDir()
	b, err := Provider{Host: host}.Open(context.Background(), sandbox.Spec{Figaro: scope, Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	s, err := b.Sessions().Start(sandbox.ExecRequest{Command: fmt.Sprintf("echo $$ > %q", filepath.Join(dir, "pid"))})
	if err != nil {
		t.Fatal(err)
	}
	<-s.Done()
	return b.Sessions(), s, reusedPidRead(t, filepath.Join(dir, "pid"))
}

func takePid(t *testing.T, n int, start func() (int, func())) int {
	t.Helper()
	for range 200 {
		if err := os.WriteFile("/proc/sys/kernel/ns_last_pid", []byte(strconv.Itoa(n-1)), 0); err != nil {
			t.Skipf("cannot steer pids: %v", err)
		}
		pid, undo := start()
		if pid == n {
			return pid
		}
		undo()
	}
	t.Skip("never landed on the reused pid")
	return 0
}

func pidGoneWithin(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || strings.Contains(string(raw), ") Z ") {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const inPidNamespace = "FIGARO_TEST_IN_PID_NAMESPACE"

func TestAReapNeverSignalsAPidReusedAfterALeaderExited(t *testing.T) {
	if os.Getenv(inPidNamespace) != "1" {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			t.Skip("needs unshare to steer pid reuse in a private pid namespace")
		}
		cmd := exec.Command(unshare, "-Urpf", "--mount-proc", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), inPidNamespace+"=1")
		out, err := cmd.CombinedOutput()
		if strings.Contains(string(out), "--- SKIP") && !strings.Contains(string(out), "--- PASS") {
			t.Skipf("the namespace run skipped:\n%s", out)
		}
		if err != nil {
			t.Fatalf("in a private pid namespace:\n%s", out)
		}
		return
	}
	for _, how := range []string{"KillScope", "Remove"} {
		for _, victim := range []string{"another aria's session", "an unrelated setsid process"} {
			t.Run(how+"/"+victim, func(t *testing.T) {
				host := NewHost(DefaultTTL)
				sessA, exited, n := exitedLeader(t, host, "aria-a")
				var start func() (int, func())
				switch victim {
				case "another aria's session":
					dir := t.TempDir()
					b, err := Provider{Host: host}.Open(context.Background(), sandbox.Spec{Figaro: "aria-b", Workspace: dir})
					if err != nil {
						t.Fatal(err)
					}
					start = func() (int, func()) {
						pidf := filepath.Join(dir, "pid")
						os.Remove(pidf)
						s, err := b.Sessions().Start(sandbox.ExecRequest{Command: fmt.Sprintf("echo $$ > %q; exec sleep 300", pidf)})
						if err != nil {
							t.Fatal(err)
						}
						pid := reusedPidRead(t, pidf)
						return pid, func() { b.Sessions().Remove(s.ID()) }
					}
				default:
					start = func() (int, func()) {
						cmd := exec.Command("sleep", "300")
						cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
						if err := cmd.Start(); err != nil {
							t.Fatal(err)
						}
						go cmd.Wait()
						pid := cmd.Process.Pid
						t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
						return pid, func() { syscall.Kill(pid, syscall.SIGKILL) }
					}
				}
				pid := takePid(t, n, start)
				if pidGoneWithin(pid, 50*time.Millisecond) {
					t.Fatal("canary: the victim is not running")
				}
				switch how {
				case "KillScope":
					host.KillScope("aria-a")
				case "Remove":
					sessA.Remove(exited.ID())
				}
				if pidGoneWithin(pid, 2*time.Second) {
					t.Errorf("%s of aria-a, whose leader %d exited, killed %s that reused pid %d", how, n, victim, pid)
				}
			})
		}
	}
}
