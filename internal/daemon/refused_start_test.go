//go:build linux

package daemon

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/store/storetest"
	"github.com/jack-work/jkrpc"
)

func TestRefusedStartHelper(t *testing.T) {
	if os.Getenv("REFUSED_START_HELPER") == "" {
		t.Skip("child half of TestARefusedStartAnswersTheQueueThenExits78")
	}
	Run()
	os.Exit(0)
}

// The whole start, through Run: a store from a newer build is refused before
// anything opens it, the call systemd queued is answered with the reason,
// and the process exits 78, which the units do not restart.
func TestARefusedStartAnswersTheQueueThenExits78(t *testing.T) {
	dir := t.TempDir()
	state, config, run, home := filepath.Join(dir, "state"), filepath.Join(dir, "config"), filepath.Join(dir, "run"), filepath.Join(dir, "home")
	for _, d := range []string{config, run, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(state, "arias")
	storetest.Conversation(t, live, 1)
	storetest.Generation(t, live, 99)
	before := storetest.Print(t, live)

	sock := filepath.Join(dir, "angelus.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	f, err := ln.File()
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	id := int64(3)
	if err := jkrpc.NewConn(c).Send(jkrpc.Message{JSONRPC: "2.0", ID: &id, Method: "angelus.status"}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "-c", `LISTEN_PID=$$ exec "$0" -test.run=^TestRefusedStartHelper$ -test.count=1`, os.Args[0])
	cmd.Env = []string{
		"REFUSED_START_HELPER=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"FIGARO_STATE_DIR=" + state, "FIGARO_CONFIG_DIR=" + config, "FIGARO_RUNTIME_DIR=" + run,
		"FIGARO_CACHE_DIR=" + filepath.Join(dir, "cache"), "FIGARO_NO_SELF_SPAWN=1",
		"LISTEN_FDS=1", "LISTEN_FDNAMES=angelus",
	}
	cmd.ExtraFiles = []*os.File{f}
	out := &strings.Builder{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var exit *exec.ExitError
	select {
	case err := <-done:
		if !errors.As(err, &exit) || exit.ExitCode() != exitRefusedStart {
			t.Fatalf("the refused start exited %v, want %d:\n%s", err, exitRefusedStart, out)
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the refused start never exited:\n%s", out)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := jkrpc.NewConn(c).Recv()
	if err != nil || msg.Error == nil || !strings.Contains(msg.Error.Message, "newer build") {
		t.Fatalf("the queued call got %+v (err %v):\n%s", msg, err, out)
	}
	if after := storetest.Print(t, live); len(after) != len(before) {
		t.Fatal("the refused start wrote the store")
	}
	for k, v := range before {
		if storetest.Print(t, live)[k] != v {
			t.Fatalf("the refused start changed %s", k)
		}
	}
}
