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

	"github.com/jack-work/jkrpc"
)

// A start that fails after the CLI endpoint took its socket (here the node
// endpoint, whose credentials are missing) must still answer the call systemd
// queued on it: the queue outlives the process and would start it again.
func TestAStartThatFailsAfterItsEndpointsAnswersTheirQueue(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	conf := "[endpoint.tls]\nlisten = \"127.0.0.1:0\"\ncert = \"" + missing + "/c.pem\"\nkey = \"" + missing + "/k.pem\"\nclient_ca = \"" + missing + "/ca.pem\"\n"
	queuedCallAnswered(t, conf, nil, "endpoint.tls")
}

// A pool daemon refuses debug logs before it opens the store; that exit
// answers the queue too.
func TestAPoolDaemonRefusingDebugLogsAnswersTheQueue(t *testing.T) {
	conf := "[authz]\npolicy = \"policy.toml\"\n[worker.pools.chat-groups]\nenabled = true\noutfit = \"broker-group\"\nprovider = \"rou2\"\nrou2_lease_class = \"chat-group\"\nrou2_url = \"http://127.0.0.1:9110\"\nsay_url = \"https://broker.example/groups/say\"\nworkers = [\"worker0\"]\n"
	queuedCallAnswered(t, conf, []string{"FIGARO_LOG_LEVEL=debug"}, "debug logs")
}

func queuedCallAnswered(t *testing.T, conf string, env []string, want string) {
	t.Helper()
	dir := t.TempDir()
	state, config, run, home := filepath.Join(dir, "state"), filepath.Join(dir, "config"), filepath.Join(dir, "run"), filepath.Join(dir, "home")
	for _, d := range []string{state, config, run, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(config, "config.toml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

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
	id := int64(4)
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
	cmd.Env = append(cmd.Env, env...)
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
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("the failed start exited %v, want 1:\n%s", err, out)
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the failed start never exited:\n%s", out)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := jkrpc.NewConn(c).Recv()
	if err != nil || msg.Error == nil || !strings.Contains(msg.Error.Message, want) {
		t.Fatalf("the queued call got %+v (err %v):\n%s", msg, err, out)
	}
}
