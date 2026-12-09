//go:build linux

package boot

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	if os.Getenv(foreignOldAgentEnv+"_PIDONLY") == "1" {
		if err := os.WriteFile(filepath.Join(dir, "agent.pid"), []byte("1"), 0o666); err != nil {
			os.Exit(2)
		}
		time.Sleep(time.Minute)
		return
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
	foreignAgentIsLeftAlone(t, "")
}

func TestAnOldAgentReallyRunByAnotherUserIsLeftAloneWhateverIsAtItsPidPath(t *testing.T) {
	foreignAgentIsLeftAlone(t, "fifo")
}

func foreignAgentIsLeftAlone(t *testing.T, pidKind string) {
	unshare := foreignUserNamespaceOrSkip(t)
	shortRetireWait(t)
	parent, err := os.MkdirTemp(sharedTempRoot(), "hf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	if err := os.Chmod(parent, 0o711); err != nil {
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
	if err := os.Chmod(oldDir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(unshare, "--user", "--map-auto", "--setuid", "0", "--setgid", "0", bin, "-test.run=^TestForeignOldAgentHelperProcess$")
	cmd.Dir = parent
	cmd.Env = append(os.Environ(), foreignOldAgentEnv+"="+oldDir)
	if err := cmd.Start(); err != nil {
		t.Fatalf("cannot start a process as another user although a user namespace can be made here: %v", err)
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
			t.Fatal("the process as another user exited before it listened although a user namespace can be made here")
		default:
		}
	}
	if !up {
		t.Fatal("the process as another user never started listening")
	}
	want := hostUID(t, cmd.Process.Pid)
	if want == os.Getuid() {
		t.Fatalf("the helper is uid %d, the same as ours, although it was started in a user namespace", want)
	}
	conn, err := net.Dial("unix", HushAgentSocket(oldDir))
	if err != nil {
		t.Fatal(err)
	}
	uid, err := peerUID(conn)
	conn.Close()
	if err != nil || uid != want {
		t.Fatalf("the peer of an agent run by uid %d was read as uid %d (%v)", want, uid, err)
	}
	isolatedClaim(t, oldDir)
	if pidKind != "" {
		makePidPathOfKind(t, oldDir, pidKind)
	}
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

func sharedTempRoot() string {
	for _, root := range []string{"/var/tmp", "/tmp"} {
		if fi, err := os.Stat(root); err == nil && fi.IsDir() && fi.Mode().Perm()&0o001 != 0 {
			return root
		}
	}
	return ""
}

func hostUID(t *testing.T, pid int) int {
	t.Helper()
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatalf("cannot read the helper's user: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			if fields := strings.Fields(rest); len(fields) > 0 {
				if uid, err := strconv.Atoi(fields[0]); err == nil {
					return uid
				}
			}
		}
	}
	t.Fatal("the helper's user is not in /proc")
	return 0
}

func foreignUserNamespaceOrSkip(t *testing.T) string {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare (util-linux) is not installed; the foreign-user tests are proved by the host run recorded in the lane report")
	}
	probe := exec.Command(unshare, "--user", "--map-auto", "--setuid", "0", "--setgid", "0", "true")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("this host cannot make a user namespace with subordinate ids (%v: %s); the foreign-user tests are proved by the host run recorded in the lane report", err, strings.TrimSpace(string(out)))
	}
	return unshare
}

func TestAPidFileReallyOwnedByAnotherUserRefusesTheStart(t *testing.T) {
	unshare := foreignUserNamespaceOrSkip(t)
	shortRetireWait(t)
	parent, err := os.MkdirTemp(sharedTempRoot(), "hp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	if err := os.Chmod(parent, 0o711); err != nil {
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
	if err := os.Chmod(oldDir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(unshare, "--user", "--map-auto", "--setuid", "0", "--setgid", "0", bin, "-test.run=^TestForeignOldAgentHelperProcess$")
	cmd.Dir = parent
	cmd.Env = append(os.Environ(), foreignOldAgentEnv+"="+oldDir, foreignOldAgentEnv+"_PIDONLY=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("cannot start a process as another user although a user namespace can be made here: %v", err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-exited })
	pid := filepath.Join(oldDir, "agent.pid")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Lstat(pid); err == nil {
			break
		}
		select {
		case <-exited:
			t.Fatal("the process as another user exited before it wrote its pid file")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the process as another user never wrote its pid file")
		}
	}
	want := hostUID(t, cmd.Process.Pid)
	if want == os.Getuid() {
		t.Fatalf("the helper is uid %d, the same as ours, although it was started in a user namespace", want)
	}
	isolatedClaim(t, oldDir)
	started := 0
	err = ensureStarted(context.Background(), func() error { started++; return nil }, true, filepath.Join(t.TempDir(), "new"))
	if err == nil || !strings.Contains(err.Error(), "owned by uid "+strconv.Itoa(want)) || !strings.Contains(err.Error(), pid) {
		t.Fatalf("a pid file really owned by uid %d did not refuse the start: %v", want, err)
	}
	if started != 0 {
		t.Fatal("an agent was started next to a pid file owned by another user")
	}
	if _, statErr := os.Lstat(pid); statErr != nil {
		t.Fatalf("the foreign pid file was removed: %v", statErr)
	}
}
