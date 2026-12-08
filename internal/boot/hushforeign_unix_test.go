//go:build linux

package boot

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const foreignOldAgentEnv = "FIGARO_HUSH_FOREIGN_OLD_AGENT"

func TestForeignOldAgentHelperProcess(t *testing.T) {
	dir := os.Getenv(foreignOldAgentEnv)
	if dir == "" {
		t.Skip("runs only as the child that is an old agent run by another user")
	}
	ln, err := net.Listen("unix", HushAgentSocket(dir))
	if err != nil {
		os.Exit(2)
	}
	if err := os.Chmod(HushAgentSocket(dir), 0o777); err != nil {
		os.Exit(2)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			buf := make([]byte, 4096)
			n, _ := c.Read(buf)
			os.WriteFile(filepath.Join(dir, "received"), buf[:n], 0o666)
			c.Write([]byte(`{"ok":true}` + "\n"))
			c.Close()
		}()
	}
}

func TestAnOldAgentReallyRunByAnotherUserReceivesNothing(t *testing.T) {
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare is not installed")
	}
	shortRetireWait(t)
	parent := shortTempDir(t)
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(parent, "helper.test")
	if err := copyHelperExecutable(os.Args[0], bin); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(parent, "old")
	if err := os.MkdirAll(oldDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(oldDir, 0o777); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(unshare, "--user", "--map-auto", "--setuid", "0", "--setgid", "0", bin, "-test.run=^TestForeignOldAgentHelperProcess$")
	cmd.Dir = parent
	cmd.Env = append(os.Environ(), foreignOldAgentEnv+"="+oldDir)
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a process as another user: %v", err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-exited })
	up := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !up; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Lstat(HushAgentSocket(oldDir)); err == nil {
			up = true
		}
		select {
		case <-exited:
			t.Skip("a process as another user could not be started here (no subordinate ids?)")
		default:
		}
	}
	if !up {
		t.Skip("the process as another user never started listening")
	}
	conn, err := net.Dial("unix", HushAgentSocket(oldDir))
	if err != nil {
		t.Fatal(err)
	}
	uid, err := peerUID(conn)
	conn.Close()
	if err != nil || uid == os.Getuid() {
		t.Skip("the helper did not end up as another user on this system")
	}
	isolatedClaim(t, oldDir)
	logs := captureLogs(t)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, filepath.Join(t.TempDir(), "new")); err != nil || calls != 1 {
		t.Fatalf("an old agent run by another user stopped the start (calls %d): %v", calls, err)
	}
	if raw, err := os.ReadFile(filepath.Join(oldDir, "received")); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		t.Fatalf("an agent really run by another user was sent %q", raw)
	}
	if !strings.Contains(logs.String(), "not run by this user") && !strings.Contains(logs.String(), "not ours") {
		t.Fatalf("the skip was not said: %q", logs.String())
	}
}

func copyHelperExecutable(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(to, 0o755)
}
