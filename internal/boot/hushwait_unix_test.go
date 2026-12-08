//go:build !windows

package boot

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const waitHolderEnv = "FIGARO_HUSH_WAIT_HOLDER"

func TestHushWaitHolderProcess(t *testing.T) {
	dir := os.Getenv(waitHolderEnv)
	if dir == "" {
		t.Skip("runs only as the lock-holding child of the hush wait tests")
	}
	f, err := os.OpenFile(filepath.Join(dir, "agent.pid"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		os.Exit(2)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		os.Exit(2)
	}
	f.Truncate(0)
	f.WriteString(strconv.Itoa(os.Getpid()))
	if ms, _ := strconv.Atoi(os.Getenv(waitHolderEnv + "_LISTEN_MS")); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		ln, err := net.Listen("unix", HushAgentSocket(dir))
		if err != nil {
			os.Exit(2)
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
	}
	if ms, _ := strconv.Atoi(os.Getenv(waitHolderEnv + "_EXIT_MS")); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return
	}
	time.Sleep(time.Minute)
}

type waitHolder struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func startWaitHolder(t *testing.T, dir string, env ...string) *waitHolder {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHushWaitHolderProcess$")
	cmd.Env = append(append(os.Environ(), waitHolderEnv+"="+dir), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &waitHolder{cmd: cmd, done: make(chan struct{})}
	go func() { cmd.Wait(); close(h.done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-h.done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, _ := os.ReadFile(filepath.Join(dir, "agent.pid"))
		if string(raw) == strconv.Itoa(cmd.Process.Pid) {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatal("the lock holder never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *waitHolder) alive() bool {
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

var errNotResponding = errors.New("embedded agent started but not responding")

func TestAStartThatMeetsAHolderWaitsForItToLetGoAndTriesAgain(t *testing.T) {
	dir := t.TempDir()
	h := startWaitHolder(t, dir, waitHolderEnv+"_EXIT_MS=300")
	calls := 0
	ensure := func() error {
		calls++
		if h.alive() {
			return errNotResponding
		}
		return nil
	}
	if err := ensureReadyAfterTheHolderLetsGo(ensure, dir, 10*time.Second); err != nil {
		t.Fatalf("the start did not recover once the holder let go: %v", err)
	}
	if calls != 2 {
		t.Fatalf("ensure ran %d times, want 2 (fail, wait, retry)", calls)
	}
}

func TestAStartThatMeetsAHolderThatNeverLetsGoFailsNamingThePidAndTheLock(t *testing.T) {
	dir := t.TempDir()
	h := startWaitHolder(t, dir)
	calls := 0
	start := time.Now()
	err := ensureReadyAfterTheHolderLetsGo(func() error { calls++; return errNotResponding }, dir, 400*time.Millisecond)
	if err == nil {
		t.Fatal("a holder that never lets go did not fail the start")
	}
	if !errors.Is(err, errNotResponding) {
		t.Fatalf("the failure lost the start error: %v", err)
	}
	for _, want := range []string{strconv.Itoa(h.cmd.Process.Pid), filepath.Join(dir, "agent.pid")} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the failure does not name %q: %v", want, err)
		}
	}
	if calls != 1 {
		t.Fatalf("ensure ran %d times, want 1 (a holder that never lets go is not retried)", calls)
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Fatal("the start gave up before its wait ran out")
	}
	time.Sleep(100 * time.Millisecond)
	if !h.alive() {
		t.Fatal("the holder was stopped by the start")
	}
}

func TestAHolderThatBindsDuringTheWaitEndsTheWait(t *testing.T) {
	dir := t.TempDir()
	h := startWaitHolder(t, dir, waitHolderEnv+"_LISTEN_MS=300")
	start := time.Now()
	calls := 0
	ensure := func() error {
		calls++
		if !hushAgentAnswers(dir) {
			return errNotResponding
		}
		return nil
	}
	if err := ensureReadyAfterTheHolderLetsGo(ensure, dir, 20*time.Second); err != nil {
		t.Fatalf("the start did not recover once the holder bound its socket: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("a holder that came up was waited on as if it were still stuck")
	}
	if !h.alive() {
		t.Fatal("a holder that came up was stopped")
	}
}

func TestAFailedStartWithNoHolderIsNotWaitedOnOrRetried(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	start := time.Now()
	err := ensureReadyAfterTheHolderLetsGo(func() error { calls++; return errNotResponding }, dir, time.Minute)
	if !errors.Is(err, errNotResponding) {
		t.Fatalf("got %v, want the start error", err)
	}
	if calls != 1 || time.Since(start) > 2*time.Second {
		t.Fatalf("a start nobody holds the lock against was retried or waited on (calls %d, %s)", calls, time.Since(start))
	}
}

func TestAPidFileNobodyLocksIsNotWaitedOn(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	held, settled, _ := waitOutHushHolder(dir, time.Minute)
	if held || !settled || time.Since(start) > 2*time.Second {
		t.Fatalf("an unlocked pid file counted as a holder (held %v, settled %v)", held, settled)
	}
}

func TestNothingInTheHushStartPathSignalsAProcess(t *testing.T) {
	files, err := filepath.Glob("hush*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no hush sources found: %v", err)
	}
	forbidden := []string{"syscall.Kill(", ".Signal(", "Process.Kill(", "unix.Kill(", "unix.PidfdSendSignal(", "SIGTERM", "SIGKILL", "FindProcess("}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range forbidden {
			if strings.Contains(string(raw), bad) {
				t.Errorf("%s contains %q: figaro never signals a hush agent", f, bad)
			}
		}
	}
}

func TestTheAgentLockIsNotHeldWhileAStartWaitsForAHolder(t *testing.T) {
	dir := t.TempDir()
	h := startWaitHolder(t, dir)
	wait := hushStartWait
	hushStartWait = 600 * time.Millisecond
	t.Cleanup(func() { hushStartWait = wait })
	waiting := make(chan struct{})
	finished := make(chan error, 1)
	first := true
	go func() {
		finished <- ensureStarted(func() error {
			if first {
				first = false
				defer close(waiting)
			}
			return errNotResponding
		}, true, dir)
	}()
	<-waiting
	time.Sleep(100 * time.Millisecond)
	if !hushAgentMu.TryLock() {
		t.Fatal("the agent lock was held while the start waited for the holder")
	}
	hushAgentMu.Unlock()
	if err := <-finished; err == nil {
		t.Fatal("a holder that never lets go did not fail the start")
	}
	if !h.alive() {
		t.Fatal("the holder was stopped")
	}
}
