//go:build unix

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jack-work/figaro/internal/progress"
	"github.com/jack-work/figaro/internal/sdnotify"
)

func fakeManager(t *testing.T, watchdog string) (*sdnotify.Notifier, <-chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "notify")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 1024)
	go func() {
		buf := make([]byte, 4096)
		oob := make([]byte, unix.CmsgSpace(4))
		for {
			n, oobn, _, _, err := ln.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			if cmsgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, c := range cmsgs {
					fds, _ := unix.ParseUnixRights(&c)
					for _, fd := range fds {
						unix.Close(fd)
					}
				}
			}
			msgs <- string(buf[:n])
		}
	}()
	env := map[string]string{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": watchdog}
	return sdnotify.Take(func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, os.Getpid()), msgs
}

func heard(msgs <-chan string, want string, within time.Duration) bool {
	deadline := time.After(within)
	for {
		select {
		case m := <-msgs:
			if m == want {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// From the signal the seal will close the endpoint the probe dials; the stop is
// bounded by TimeoutStopSec, not by the watchdog.
func TestAStoppingDaemonIsKeptAliveThoughItsEndpointNoLongerAnswers(t *testing.T) {
	n, msgs := fakeManager(t, "200000")
	m := tellManager(n, time.Hour, time.Minute)
	m.serving(func(context.Context) error { return errors.New("sealed") })
	if heard(msgs, "WATCHDOG=1", 300*time.Millisecond) {
		t.Fatal("pinged for an endpoint that does not answer")
	}
	m.stopping()
	if !heard(msgs, "WATCHDOG=1", time.Second) {
		t.Fatal("no keep-alive once stopping")
	}
}

// A signal can land before boot.ready: the drain starts first and the endpoint
// still comes up behind it.
func TestASignalBeforeReadyStillLeavesTheWatchdogBlind(t *testing.T) {
	n, msgs := fakeManager(t, "200000")
	m := tellManager(n, time.Hour, time.Minute)
	m.stopping()
	m.serving(func(context.Context) error { return errors.New("sealed") })
	if !heard(msgs, "WATCHDOG=1", time.Second) {
		t.Fatal("a daemon stopping since before READY got no keep-alive")
	}
}

// Take unsets NOTIFY_SOCKET at Run's first line, so the lock wait must reach
// the manager through the notifier: a wait decided by the environment would
// never wait under a unit, and the start beat would overwrite its STATUS.
func TestALockWaitUnderAUnitIsToldThroughTheNotifierTheStartTook(t *testing.T) {
	n, msgs := fakeManager(t, "")
	m := tellManager(n, time.Hour, time.Minute)
	defer m.serving(nil)
	status := m.lockWaitStatus()
	if status == nil {
		t.Fatal("a start under a service manager does not wait out a tool holding the store")
	}
	status("waiting for the store lock held by doctor gc (pid 7)")
	if !heard(msgs, "STATUS=waiting for the store lock held by doctor gc (pid 7)", 2*time.Second) {
		t.Fatal("the manager was not told what the start waits on")
	}
	if stage, _ := progress.Sample(); stage != "waiting for the store lock held by doctor gc (pid 7)" {
		t.Fatalf("the start beat would report %q", stage)
	}
	if (&manager{n: nil}).lockWaitStatus() != nil {
		t.Fatal("a start with no service manager waits on a tool instead of failing fast")
	}
}

// Under Type=notify an exit before READY is a failed start whatever its
// code, and Restart=on-failure reruns it while the other angelus holds the
// store. The unit exit is one the units name in RestartPreventExitStatus;
// a self-spawned daemon still exits 0, which its CLI reads as "stood down".
func TestAStartThatLosesTheStoreExitsWithACodeTheUnitsDoNotRestart(t *testing.T) {
	n, _ := fakeManager(t, "")
	if got := tellManager(n, time.Hour, time.Minute).storeHeldExit(); got != exitStoreHeldElsewhere {
		t.Fatalf("under a service manager the lost start exits %d, want %d", got, exitStoreHeldElsewhere)
	}
	if got := (&manager{}).storeHeldExit(); got != 0 {
		t.Fatalf("a self-spawned lost start exits %d, want 0", got)
	}
	for _, path := range []string{"../../nix/hm-module.nix", "../../nix/module.nix"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), fmt.Sprintf(`RestartPreventExitStatus = "%d %d";`, exitStoreHeldElsewhere, exitRefusedStart)) {
			t.Fatalf("%s does not keep a lost or refused start from being rerun", path)
		}
	}
}
