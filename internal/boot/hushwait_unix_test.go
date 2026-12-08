//go:build !windows

package boot

import (
	"context"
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

func shortTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "hw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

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
			t.Fatalf("the lock holder never came up (%s)", (&waitHolder{cmd: cmd, done: h.done}).describe(dir))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func holderLockHeld(dir string) bool {
	f, err := openPidFile(filepath.Join(dir, "agent.pid"), false)
	if err != nil {
		return false
	}
	defer f.Close()
	return !lockFree(f)
}

func (h *waitHolder) describe(dir string) string {
	state := "running"
	if !h.alive() {
		state = "exited"
		if h.cmd.ProcessState != nil {
			state = "exited: " + h.cmd.ProcessState.String()
		}
	}
	_, sockErr := os.Lstat(HushAgentSocket(dir))
	return "holder " + state + "; lock held: " + strconv.FormatBool(holderLockHeld(dir)) + "; socket: " + func() string {
		if sockErr == nil {
			return "present"
		}
		return sockErr.Error()
	}()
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
		if holderLockHeld(dir) {
			return errNotResponding
		}
		return nil
	}
	if err := ensureReadyAfterTheHolderLetsGo(context.Background(), ensure, dir, 10*time.Second); err != nil {
		t.Fatalf("the start did not recover once the holder let go: %v (%s)", err, h.describe(dir))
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
	err := ensureReadyAfterTheHolderLetsGo(context.Background(), func() error { calls++; return errNotResponding }, dir, 400*time.Millisecond)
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
	dir := shortTempDir(t)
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
	if err := ensureReadyAfterTheHolderLetsGo(context.Background(), ensure, dir, 20*time.Second); err != nil {
		t.Fatalf("the start did not recover once the holder bound its socket: %v (%s)", err, h.describe(dir))
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("a holder that came up was waited on as if it were still stuck (%s)", h.describe(dir))
	}
	if !h.alive() {
		t.Fatalf("a holder that came up was stopped (%s)", h.describe(dir))
	}
}

func TestAFailedStartWithNoHolderIsNotWaitedOnOrRetried(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	start := time.Now()
	err := ensureReadyAfterTheHolderLetsGo(context.Background(), func() error { calls++; return errNotResponding }, dir, time.Minute)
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
	held, settled, _ := waitOutHushHolder(context.Background(), dir, time.Minute)
	if held || !settled || time.Since(start) > 2*time.Second {
		t.Fatalf("an unlocked pid file counted as a holder (held %v, settled %v)", held, settled)
	}
}

func TestACancelledWaitStopsAtOnceAndSaysSo(t *testing.T) {
	dir := t.TempDir()
	h := startWaitHolder(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)
	start := time.Now()
	err := ensureReadyAfterTheHolderLetsGo(ctx, func() error { return errNotResponding }, dir, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("a cancelled wait did not say so: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a cancelled wait kept waiting")
	}
	if !h.alive() {
		t.Fatal("the holder was stopped")
	}
}

func TestAPidFileThatIsAFifoIsNotOpenedOrWaitedOn(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "agent.pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		held, settled, _ := waitOutHushHolder(context.Background(), dir, time.Minute)
		done <- !held && settled
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("a fifo in place of the pid file counted as a holder")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a fifo in place of the pid file blocked the wait")
	}
}

func TestThePidInTheErrorIsOnlyDigits(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, "agent.pid"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	f.WriteString("12\x1b[m34\nrm -rf")
	err = ensureReadyAfterTheHolderLetsGo(context.Background(), func() error { return errNotResponding }, dir, 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "(pid 1234)") || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("the pid text reached the error unfiltered: %q", err)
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
		finished <- ensureStarted(context.Background(), func() error {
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

func openFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("cannot count open descriptors: %v", err)
	}
	return len(entries)
}

func TestNoCheckOfAPidFileLeaksADescriptor(t *testing.T) {
	dir := shortTempDir(t)
	pid := filepath.Join(dir, "agent.pid")
	if err := os.WriteFile(pid, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := shortTempDir(t)
	before := openFDs(t)
	for i := 0; i < 200; i++ {
		awaitHushAgentExit(context.Background(), dir, time.Millisecond)
		awaitHushAgentExit(context.Background(), missing, time.Millisecond)
		waitOutHushHolder(context.Background(), dir, time.Millisecond)
		HushAgentPidText(dir)
	}
	if after := openFDs(t); after > before+2 {
		t.Fatalf("200 rounds of checks left %d descriptors open (was %d)", after, before)
	}
}

func TestTheProbeOfALockLeavesItFreeForTheAgentThatTakesItNext(t *testing.T) {
	dir := shortTempDir(t)
	pid := filepath.Join(dir, "agent.pid")
	if err := os.WriteFile(pid, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe, err := os.Open(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if !lockFree(probe) {
		t.Fatal("an unlocked file was reported as held")
	}
	agent, err := os.OpenFile(pid, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	if err := syscall.Flock(int(agent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the probe kept a lock on the pid file after it reported it free: %v", err)
	}
}
