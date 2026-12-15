//go:build linux

package cli

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type readyCheck struct {
	storeOpen, endpointBound, pidFile bool
}

// The service manager's READY ends `systemctl restart` and releases every
// caller waiting on the switch, so it may only come once the store is open and
// the CLI endpoint is bound. READY waits on a barrier, so the daemon is held still
// while the manager looks.
func TestReadyComesOnlyAfterTheStoreIsOpenAndTheEndpointIsBound(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an isolated fixture daemon")
	}
	r := newRestartRig(t)
	path := filepath.Join(r.root, "notify")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	c := r.cmd("--angelus")
	c.Env = append(c.Env, "NOTIFY_SOCKET="+path, "WATCHDOG_USEC=4000000")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()
	defer c.Process.Kill()

	ready := make(chan readyCheck, 1)
	stopping := make(chan struct{})
	pings := make(chan struct{}, 64)
	go func() {
		buf := make([]byte, 4096)
		oob := make([]byte, unix.CmsgSpace(4))
		for {
			n, oobn, _, _, err := ln.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			msg := string(buf[:n])
			var fds []int
			if cmsgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, m := range cmsgs {
					got, _ := unix.ParseUnixRights(&m)
					fds = append(fds, got...)
				}
			}
			switch {
			case len(fds) > 0:
				_, statErr := os.Stat(filepath.Join(r.root, "state", "arias", ".unclean"))
				conn, dialErr := net.Dial("unix", r.socket())
				if dialErr == nil {
					conn.Close()
				}
				raw, _ := os.ReadFile(filepath.Join(r.root, "run", "angelus.pid"))
				ready <- readyCheck{storeOpen: statErr == nil, endpointBound: dialErr == nil, pidFile: strings.TrimSpace(string(raw)) == strconv.Itoa(c.Process.Pid)}
			case strings.Contains(msg, "STOPPING=1"):
				close(stopping)
			case msg == "WATCHDOG=1":
				pings <- struct{}{}
			}
			for _, fd := range fds {
				unix.Close(fd)
			}
		}
	}()

	select {
	case got := <-ready:
		if !got.storeOpen || !got.endpointBound || !got.pidFile {
			t.Fatalf("READY came early: %+v", got)
		}
	case err := <-exited:
		t.Fatalf("the daemon exited before READY: %v", err)
	case <-time.After(60 * time.Second):
		t.Fatal("no READY")
	}
	r.run("ls", "--json")
	select {
	case <-pings:
	case <-time.After(5 * time.Second):
		t.Fatal("no keep-alive from a serving daemon whose watchdog asks for one every second")
	}
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopping:
	case <-time.After(10 * time.Second):
		t.Fatal("no STOPPING after SIGTERM")
	}
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon outlived SIGTERM")
	}
}
