//go:build unix

package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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

// From the signal the seal will close the door the probe dials; the stop is
// bounded by TimeoutStopSec, not by the watchdog.
func TestAStoppingDaemonIsKeptAliveThoughItsDoorNoLongerAnswers(t *testing.T) {
	n, msgs := fakeManager(t, "200000")
	m := tellManager(n, time.Hour, time.Minute)
	m.serving(func(context.Context) error { return errors.New("sealed") })
	if heard(msgs, "WATCHDOG=1", 300*time.Millisecond) {
		t.Fatal("pinged for a door that does not answer")
	}
	m.stopping()
	if !heard(msgs, "WATCHDOG=1", time.Second) {
		t.Fatal("no keep-alive once stopping")
	}
}

// A signal can land before boot.ready: the drain starts first and the door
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
