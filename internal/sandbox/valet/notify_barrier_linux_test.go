//go:build linux

package valet

import (
	"net"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Issue 222: the barrier went out with WriteMsgUnix on a connected socket,
// which Go refuses, so Notify returned before systemd had read MAINPID.
func TestNotifyWaitsForTheManagerToCloseTheBarrier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify")
	mgr, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	t.Setenv("NOTIFY_SOCKET", path)

	returned := make(chan error, 1)
	go func() {
		_, err := Notify("READY=1")
		returned <- err
	}()

	buf, oob := make([]byte, 256), make([]byte, unix.CmsgSpace(4))
	_ = mgr.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, _, _, err := mgr.ReadMsgUnix(buf, oob)
	if err != nil || string(buf[:n]) != "READY=1" {
		t.Fatalf("state: %q, %v", buf[:n], err)
	}
	n, oobn, _, _, err := mgr.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatalf("no barrier reached the manager: %v", err)
	}
	if string(buf[:n]) != "BARRIER=1" {
		t.Fatalf("second message %q, want BARRIER=1", buf[:n])
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		t.Fatalf("barrier control messages: %v, %v", msgs, err)
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		t.Fatalf("barrier fds: %v, %v", fds, err)
	}

	select {
	case err := <-returned:
		t.Fatalf("Notify returned (%v) while the manager still held the barrier", err)
	case <-time.After(200 * time.Millisecond):
	}
	unix.Close(fds[0])
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Notify still waiting after the barrier closed")
	}
}
