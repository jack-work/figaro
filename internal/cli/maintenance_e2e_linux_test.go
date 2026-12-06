//go:build linux

package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/boot"
)

type fakeNotifySocket struct {
	path string
	mu   sync.Mutex
	got  []string
}

func listenLikeAServiceManager(t *testing.T, path string) *fakeNotifySocket {
	t.Helper()
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	n := &fakeNotifySocket{path: path}
	go func() {
		buf, oob := make([]byte, 4096), make([]byte, 1024)
		for {
			k, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, m := range msgs {
					fds, _ := syscall.ParseUnixRights(&m)
					for _, fd := range fds {
						syscall.Close(fd)
					}
				}
			}
			n.mu.Lock()
			n.got = append(n.got, string(buf[:k]))
			n.mu.Unlock()
		}
	}()
	return n
}

func (n *fakeNotifySocket) await(t *testing.T, prefix string, within time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		n.mu.Lock()
		for _, m := range n.got {
			if strings.HasPrefix(m, prefix) {
				n.mu.Unlock()
				return m
			}
		}
		got := append([]string{}, n.got...)
		n.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("no %q from the daemon in %s; it sent %q", prefix, within, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The take of 12-05 needed masking: a stopped daemon was started again by a
// client before the maintenance step could hold the store. Here the step
// stops the daemon itself and holds the store; the daemon a queued call
// starts meanwhile waits under the service manager, says why, outlasts the
// handoff that used to end it, and answers the call once the step lets go.
func TestMaintenanceHoldsTheStoreWhileARestartedDaemonWaitsAndThenServes(t *testing.T) {
	if testing.Short() {
		t.Skip("starts isolated fixture daemons")
	}
	r := newRestartRig(t)
	m := holdSocketLikeAManager(t, r.socket())
	first := m.activate(r, "angelus")
	r.run("ls", "--json")

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var notice strings.Builder
	held, err := boot.HoldStoreForMaintenance(ctx, filepath.Join(r.root, "state", "arias"), "su-L2 maintenance", &notice)
	if err != nil {
		t.Fatalf("maintenance never held the store: %v\n%s\n%s", err, notice.String(), first.log)
	}
	defer held.Close()
	if !strings.Contains(notice.String(), "stopping the angelus") {
		t.Fatalf("maintenance held the store without stopping the daemon: %q", notice.String())
	}
	if err := waitDone(t, first.done, 20*time.Second); err != nil {
		t.Fatalf("the stopped daemon exited badly: %v\n%s", err, first.log)
	}

	notify := listenLikeAServiceManager(t, filepath.Join(r.root, "notify.sock"))
	queued, queuedOut := startQueued(t, r.cmd("ls", "--json"))
	time.Sleep(200 * time.Millisecond)
	second := m.activate(r, "angelus", "NOTIFY_SOCKET="+notify.path)
	status := notify.await(t, "STATUS=waiting for the store lock held by ", 20*time.Second)
	if !strings.Contains(status, fmt.Sprintf("pid %d", os.Getpid())) {
		t.Fatalf("the status does not name the holder: %q", status)
	}
	select {
	case err := <-second.done:
		t.Fatalf("the daemon left while maintenance held the store: %v\n%s", err, second.log)
	case <-time.After(12 * time.Second):
	}
	select {
	case err := <-queued:
		t.Fatalf("the queued call ended while the store was held: %v\n%s", err, queuedOut)
	default:
	}

	held.Close()
	if err := waitDone(t, queued, 30*time.Second); err != nil {
		t.Fatalf("the queued call was not answered after maintenance let go: %v\n%s\n%s", err, queuedOut, second.log)
	}
	if h := boot.StoreLockHeldAt(filepath.Join(r.root, "state", ".daemon.lock")); !h.Angelus() {
		t.Fatalf("after the release the store is held by %+v, want the waiting angelus", h)
	}
	r.run("rest")
	if err := waitDone(t, second.done, 20*time.Second); err != nil {
		t.Fatalf("the daemon that waited exited badly: %v\n%s", err, second.log)
	}
}
