//go:build unix

package daemon

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

type stopLog struct {
	drains, cuts, overdue chan struct{}
}

func armedStopper(t *testing.T, bound time.Duration) (*stopper, stopLog) {
	t.Helper()
	log := stopLog{drains: make(chan struct{}, 4), cuts: make(chan struct{}, 4), overdue: make(chan struct{}, 4)}
	s := &stopper{sigs: make(chan os.Signal, 4), asks: make(chan struct{}, 4), armed: make(chan armedStop)}
	go s.run()
	s.arm(armedStop{
		drain:   func() { log.drains <- struct{}{} },
		cut:     func() { log.cuts <- struct{}{} },
		bound:   bound,
		overdue: func() { log.overdue <- struct{}{} },
	})
	return s, log
}

func expect(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

func expectNone(t *testing.T, ch chan struct{}, within time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s happened", what)
	case <-time.After(within):
	}
}

// The first SIGTERM drains; the second cuts the drain short.
func TestTheFirstSignalDrainsAndTheSecondCuts(t *testing.T) {
	s, log := armedStopper(t, time.Hour)
	s.sigs <- syscall.SIGTERM
	expect(t, log.drains, "the drain")
	expectNone(t, log.cuts, 100*time.Millisecond, "a cut on the first signal")
	s.sigs <- syscall.SIGTERM
	expect(t, log.cuts, "the cut on the second signal")
	expectNone(t, log.drains, 100*time.Millisecond, "a second drain")
}

// carry 1: stop --hup and every other StopSelf feed the same stop as SIGTERM,
// so the stop they start drains, and a SIGTERM after it cuts.
func TestStopSelfIsTheSameStopAsASignal(t *testing.T) {
	s, log := armedStopper(t, time.Hour)
	s.ask()
	expect(t, log.drains, "the drain StopSelf asked for")
	s.sigs <- syscall.SIGTERM
	expect(t, log.cuts, "the cut on a signal after StopSelf")
}

// The stop's deadline runs from the first stop, never before it.
func TestTheStopDeadlineIsArmedByTheFirstStop(t *testing.T) {
	s, log := armedStopper(t, 50*time.Millisecond)
	expectNone(t, log.overdue, 200*time.Millisecond, "a deadline with no stop asked for")
	s.ask()
	expect(t, log.drains, "the drain")
	expect(t, log.overdue, "the deadline after the stop's bound")
}

const stopsChild = "FIGARO_TEST_STOPS_CHILD"

// Before the daemon can drain, a stop ends it the way SIGTERM always did:
// killed by the signal, not left to finish starting.
func TestASignalBeforeTheDrainIsArmedEndsTheProcess(t *testing.T) {
	if os.Getenv(stopsChild) == "1" {
		catchStops()
		os.Stdout.WriteString("caught\n")
		time.Sleep(time.Minute)
		os.Exit(3)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestASignalBeforeTheDrainIsArmedEndsTheProcess$")
	cmd.Env = append(os.Environ(), stopsChild+"=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "caught\n" {
		cmd.Process.Kill()
		t.Fatalf("the child never caught its stops: %q %v", line, err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("the child ended with %v", err)
		}
		ws, ok := exit.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			t.Fatalf("the child ended with %v, want death by SIGTERM", err)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("a SIGTERM before the drain was armed left the process running")
	}
}

// A SIGTERM during the copy migration must reach the runner, which closes
// the copy's backend and then dies by the signal, instead of the process
// dying mid-write before the runner hears of it.
func TestASignalDuringTheMigrationCancelsItInsteadOfKilling(t *testing.T) {
	s := &stopper{sigs: make(chan os.Signal, 4), asks: make(chan struct{}, 4), armed: make(chan armedStop)}
	ctx, release := s.interruptible()
	go s.run()
	s.sigs <- syscall.SIGTERM
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the migration never heard the signal")
	}
	release()
	drains := make(chan struct{}, 1)
	s.arm(armedStop{drain: func() { drains <- struct{}{} }, cut: func() {}, bound: time.Hour, overdue: func() {}})
	s.ask()
	expect(t, drains, "a drain after the migration")
}
