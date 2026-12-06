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

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/jkrpc"
)

// Defends daemon.go's lost-store branch under a unit: the start answers the
// call systemd queued with the reason and exits 75, which the units do not
// rerun. Exit 0 here was a failed start (Result=protocol) that
// Restart=on-failure reran for as long as the other angelus held the store.
func TestAUnitStartThatLosesTheStoreAnswersItsQueueAndExits75(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 10 s handoff; skipped under -short")
	}
	dir := t.TempDir()
	state, config, run, home := filepath.Join(dir, "state"), filepath.Join(dir, "config"), filepath.Join(dir, "run"), filepath.Join(dir, "home")
	for _, d := range []string{state, config, run, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	held, err := boot.ClaimStore(filepath.Join(state, "arias"), boot.StoreLockAngelus)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	notify := filepath.Join(dir, "notify")
	manager, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notify, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, _, err := manager.ReadFromUnix(buf); err != nil {
				return
			}
		}
	}()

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
	id := int64(5)
	if err := jkrpc.NewConn(c).Send(jkrpc.Message{JSONRPC: "2.0", ID: &id, Method: "angelus.status"}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "-c", `LISTEN_PID=$$ exec "$0" -test.run=^TestRefusedStartHelper$ -test.count=1`, os.Args[0])
	cmd.Env = []string{
		"REFUSED_START_HELPER=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"FIGARO_STATE_DIR=" + state, "FIGARO_CONFIG_DIR=" + config, "FIGARO_RUNTIME_DIR=" + run,
		"FIGARO_CACHE_DIR=" + filepath.Join(dir, "cache"), "FIGARO_NO_SELF_SPAWN=1",
		"LISTEN_FDS=1", "LISTEN_FDNAMES=angelus", "NOTIFY_SOCKET=" + notify,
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
		if !errors.As(err, &exit) || exit.ExitCode() != exitStoreHeldElsewhere {
			t.Fatalf("the losing start exited %v, want %d:\n%s", err, exitStoreHeldElsewhere, out)
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the losing start never exited:\n%s", out)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := jkrpc.NewConn(c).Recv()
	if err != nil || msg.Error == nil || !strings.Contains(msg.Error.Message, "another angelus") {
		t.Fatalf("the queued call got %+v (err %v):\n%s", msg, err, out)
	}
}
