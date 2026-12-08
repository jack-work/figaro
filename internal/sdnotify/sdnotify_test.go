//go:build unix

package sdnotify

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type fakeManager struct {
	ln        *net.UnixConn
	msgs      chan string
	onBarrier atomic.Pointer[func()]
}

func listenManager(t *testing.T) (*Notifier, *fakeManager) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := dir + "/notify"
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	m := &fakeManager{ln: ln, msgs: make(chan string, 256)}
	go m.serve()
	return &Notifier{socket: path}, m
}

func (m *fakeManager) serve() {
	buf := make([]byte, 4096)
	oob := make([]byte, unix.CmsgSpace(4*4))
	for {
		n, oobn, _, _, err := m.ln.ReadMsgUnix(buf, oob)
		if err != nil {
			close(m.msgs)
			return
		}
		var fds []int
		if cmsgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, c := range cmsgs {
				if got, err := unix.ParseUnixRights(&c); err == nil {
					fds = append(fds, got...)
				}
			}
		}
		if len(fds) > 0 {
			if f := m.onBarrier.Load(); f != nil {
				(*f)()
			}
		}
		for _, fd := range fds {
			unix.Close(fd)
		}
		m.msgs <- string(buf[:n])
	}
}

func (m *fakeManager) next(t *testing.T, within time.Duration) string {
	t.Helper()
	select {
	case msg := <-m.msgs:
		return msg
	case <-time.After(within):
		t.Fatalf("the manager heard nothing within %s", within)
		return ""
	}
}

func (m *fakeManager) quiet(within time.Duration) []string {
	var got []string
	deadline := time.After(within)
	for {
		select {
		case msg := <-m.msgs:
			got = append(got, msg)
		case <-deadline:
			return got
		}
	}
}

func TestTheManagersVariablesAreTakenSoNoChildInheritsThem(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "/run/user/1000/systemd/notify")
	t.Setenv("WATCHDOG_USEC", "60000000")
	t.Setenv("WATCHDOG_PID", "1")
	n := Take(os.Getenv, os.Unsetenv, 1)
	if !n.Active() || n.Watchdog() != time.Minute {
		t.Fatalf("active=%v watchdog=%s", n.Active(), n.Watchdog())
	}
	out, err := exec.Command("env").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"NOTIFY_SOCKET=", "WATCHDOG_USEC=", "WATCHDOG_PID="} {
		if strings.Contains(string(out), k) {
			t.Errorf("a child inherited %s", k)
		}
	}
}

func TestAWatchdogMeantForAnotherProcessIsNotArmed(t *testing.T) {
	env := map[string]string{"NOTIFY_SOCKET": "/x", "WATCHDOG_USEC": "60000000", "WATCHDOG_PID": "99"}
	n := Take(func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, 10)
	if n.Watchdog() != 0 {
		t.Fatalf("armed a watchdog for pid 99 in pid 10: %s", n.Watchdog())
	}
	if len(env) != 0 {
		t.Fatalf("left %v for children", env)
	}
}

func TestReadyWaitsForTheManagerToReadIt(t *testing.T) {
	n, m := listenManager(t)
	release := make(chan struct{})
	hold := func() { <-release }
	m.onBarrier.Store(&hold)
	sent := make(chan error, 1)
	go func() { sent <- n.SendAndWait("READY=1") }()
	select {
	case err := <-sent:
		t.Fatalf("returned before the manager read the barrier: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if msg := m.next(t, time.Second); msg != "READY=1" {
		t.Fatalf("first datagram %q", msg)
	}
}

type steps struct{ calls, upto int64 }

func (s *steps) progress() (string, int64) {
	n := min(s.calls, s.upto)
	s.calls++
	return "copying", n
}

func extends(msg string) bool { return strings.Contains(msg, "EXTEND_TIMEOUT_USEC=") }

func TestAStartIsExtendedOnlyWhileItsCounterMoves(t *testing.T) {
	n, m := listenManager(t)
	s := &steps{upto: 3}
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		Start{Notifier: n, Every: 20 * time.Millisecond, Extend: 2 * time.Second, Progress: s.progress}.Beat(ready)
	}()
	var got []string
	for range 8 {
		got = append(got, m.next(t, time.Second))
	}
	close(ready)
	<-done
	for i, msg := range got {
		if !strings.HasPrefix(msg, "STATUS=copying (progress ") {
			t.Fatalf("sample %d carries no status: %q", i, msg)
		}
		if moved := i < 3; extends(msg) != moved {
			t.Fatalf("sample %d (counter moved: %v) extend=%v: %q\nall: %q", i, moved, extends(msg), msg, got)
		}
	}
	if !strings.Contains(got[0], "EXTEND_TIMEOUT_USEC=2000000") {
		t.Fatalf("extension is not the configured window: %q", got[0])
	}
}

func TestTheBeatStopsAtReady(t *testing.T) {
	n, m := listenManager(t)
	ready := make(chan struct{})
	done := make(chan struct{})
	var calls atomic.Int64
	go func() {
		defer close(done)
		Start{Notifier: n, Every: 10 * time.Millisecond, Extend: time.Second, Progress: func() (string, int64) {
			return "opening", calls.Add(1)
		}}.Beat(ready)
	}()
	m.next(t, time.Second)
	close(ready)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the beat did not return at ready")
	}
	m.quiet(30 * time.Millisecond)
	if late := m.quiet(100 * time.Millisecond); len(late) > 0 {
		t.Fatalf("beat on after ready: %q", late)
	}
}

func TestALongStartIsLoggedWhetherOrNotItMoves(t *testing.T) {
	n, m := listenManager(t)
	s := &steps{upto: 3}
	type line struct {
		stage  string
		n      int64
		moving bool
	}
	logged := make(chan line, 64)
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		Start{Notifier: n, Every: 10 * time.Millisecond, Extend: time.Second, Progress: s.progress,
			LogEvery: 30 * time.Millisecond, Log: func(stage string, n int64, moving bool) {
				logged <- line{stage, n, moving}
			}}.Beat(ready)
	}()
	var got []line
	for len(got) < 4 {
		select {
		case l := <-logged:
			got = append(got, l)
		case <-time.After(2 * time.Second):
			t.Fatalf("logged %d lines in 2 s: %v", len(got), got)
		}
		m.quiet(0)
	}
	close(ready)
	<-done
	if got[0].stage != "copying" || !got[0].moving {
		t.Fatalf("the first line does not say the start is moving: %+v", got[0])
	}
	if last := got[len(got)-1]; last.moving || last.n != 3 {
		t.Fatalf("a frozen start is not logged as frozen: %+v", last)
	}
}
