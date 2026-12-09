//go:build !windows

package cli

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/hush/managed"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/boot"
)

func TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown(t *testing.T) {
	isolateRuntime(t)
	short, err := os.MkdirTemp("", "hs")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(short) })
	run := filepath.Join(short, "run")
	require.NoError(t, os.MkdirAll(run, 0o700))
	ln, err := net.Listen("unix", boot.HushAgentSocket(run))
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	named := exec.Command("sleep", "30")
	require.NoError(t, named.Start())
	exited := make(chan struct{})
	go func() { named.Wait(); close(exited) }()
	t.Cleanup(func() { named.Process.Kill(); <-exited })
	pidPath := filepath.Join(run, "agent.pid")
	require.NoError(t, os.WriteFile(pidPath, []byte(strconv.Itoa(named.Process.Pid)), 0o600))
	require.NoError(t, boot.ClaimHushAgent(managed.ModeEmbedded, run))

	_, stopped, _, err := retireHushAgent()

	require.ErrorIs(t, err, errHushAgentStuck)
	require.False(t, stopped)
	require.ErrorContains(t, err, strconv.Itoa(named.Process.Pid))
	require.ErrorContains(t, err, pidPath)
	select {
	case <-exited:
		t.Fatal("the process the pid file names was signalled")
	case <-time.After(300 * time.Millisecond):
	}
	_, statErr := os.Stat(boot.HushClaimPath())
	require.NoError(t, statErr, "a second stop must still find the stuck agent")
}

var signalSpellings = []string{
	"syscall.Kill(", ".Signal(", "Process.Kill(", "unix.Kill(", "unix.Tgkill(", "unix.Tkill(",
	"PidfdSendSignal", "SYS_KILL", "SYS_TKILL", "SYS_TGKILL", "SYS_PIDFD_SEND_SIGNAL", "RawSyscall",
	"SIGTERM", "SIGKILL", "SIGHUP", "SIGINT", "FindProcess(", "killPid(", "StopProcess(", `"kill"`, `"pkill"`, `"killall"`,
	"syscall.Kill", "unix.Kill", "Tgkill", "Tkill", "syscall.Syscall(", "syscall.Syscall6(", "unix.Syscall(", "unix.Syscall6(", "RawSyscall6",
	`/kill"`, "exec.Command(", "exec.CommandContext(", "os.StartProcess(",
}

var methodExpressionOfHush = regexp.MustCompile(`\(\*?[A-Za-z_][A-Za-z0-9_.]*Hush\)\.`)

var aliasOfHush = regexp.MustCompile(`(?m)^\s*(type\s+)?[A-Za-z_][A-Za-z0-9_]*\s*=\s*\*?(managed\.)?Hush\b`)

var renamedManagedImport = regexp.MustCompile(`^\s*(?:import\s+)?([A-Za-z_.][A-Za-z0-9_]*)\s+"github\.com/jack-work/hush/managed"`)

var speedBumpMemberAcrossLines = regexp.MustCompile(`\.[ \t]*\r?\n\s*(Encrypt|Decrypt)\b`)

var speedBumpStartAcrossLines = regexp.MustCompile(`\.[ \t]*\r?\n\s*(EnsureReady|EnsureGrant)\b`)

var hushMemberValue = regexp.MustCompile(`\.(Encrypt|Decrypt)\b`)

func renamesTheManagedImport(line string) bool {
	m := renamedManagedImport.FindStringSubmatch(line)
	return m != nil && m[1] != "import"
}

var renamedSignalImport = regexp.MustCompile(`(?m)^([ \t]+|import[ \t]+)[A-Za-z_.][A-Za-z0-9_]*[ \t]+"(syscall|golang\.org/x/sys/unix|os/exec)"`)

func TestNothingThatStartsOrStopsAHushAgentSignalsAProcess(t *testing.T) {
	var files []string
	for _, pattern := range []string{"hush*.go", filepath.Join("..", "boot", "hush*.go"), filepath.Join("..", "boot", "peeruid*.go")} {
		found, err := filepath.Glob(pattern)
		require.NoError(t, err)
		files = append(files, found...)
	}
	require.NotEmpty(t, files)
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		scanned++
		for _, bad := range signalSpellings {
			require.NotContains(t, string(raw), bad, "%s: figaro never signals a hush agent", f)
		}
		require.False(t, renamedSignalImport.Match(raw), "%s imports syscall, unix or exec under another name", f)
	}
	require.Greater(t, scanned, 7)
}

func TestEveryStartOfTheHushAgentGoesThroughTheOneEntryPoint(t *testing.T) {
	entry := filepath.Join("..", "boot", "hushagent.go")
	roots := []string{"..", filepath.Join("..", "..", "cmd")}
	checked := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checked++
			isEntry := filepath.Clean(path) == filepath.Clean(entry)
			if strings.Contains(path, "hush") && speedBumpMemberAcrossLines.MatchString(string(raw)) {
				t.Errorf("%s names Encrypt or Decrypt across a line break (a speed bump, not a proof; the strace e2e is the proof): they start an agent behind the entry point's back", path)
			}
			if speedBumpStartAcrossLines.MatchString(string(raw)) {
				t.Errorf("%s names EnsureReady or EnsureGrant across a line break: every start goes through the entry point", path)
			}
			for n, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				if methodExpressionOfHush.MatchString(line) || aliasOfHush.MatchString(line) || renamesTheManagedImport(line) {
					t.Errorf("%s:%d uses a method expression of, or an alias for, the managed hush type: it can start the agent behind the entry point's back", path, n+1)
				}
				if strings.Contains(line, "EnsureReady") && !(isEntry && strings.Contains(line, "ensureHushReadyWith(")) {
					t.Errorf("%s:%d names EnsureReady outside the entry point's own calls: every start goes through boot.EnsureHushReady", path, n+1)
				}
				if strings.Contains(line, "EnsureGrant") && !(isEntry && strings.Contains(line, "ensureHushReadyWith(")) && !strings.Contains(line, "EnsureHushGrant") {
					t.Errorf("%s:%d names EnsureGrant outside the entry point: grants go through boot.EnsureHushGrant", path, n+1)
				}
				if hushMemberValue.MatchString(line) && strings.Contains(path, "hush") {
					t.Errorf("%s:%d names Encrypt or Decrypt on the agent from a hush file, called or not: they start an agent behind the entry point's back", path, n+1)
				}
			}
			return nil
		})
		require.NoError(t, err)
	}
	require.Greater(t, checked, 100)
}

func TestTheScansReadImportsAndMethodValuesRight(t *testing.T) {
	require.False(t, renamesTheManagedImport(`import "github.com/jack-work/hush/managed"`))
	require.False(t, renamesTheManagedImport(`	"github.com/jack-work/hush/managed"`))
	require.True(t, renamesTheManagedImport(`import mh "github.com/jack-work/hush/managed"`))
	require.True(t, renamesTheManagedImport(`	mh "github.com/jack-work/hush/managed"`))
	require.True(t, hushMemberValue.MatchString("f := h.Encrypt"))
	require.True(t, hushMemberValue.MatchString("h.Decrypt(x)"))
	require.False(t, hushMemberValue.MatchString("h.EncryptAll(x)"))
}

func TestTheLineBreakScanIsASpeedBumpNotAProof(t *testing.T) {
	require.True(t, speedBumpMemberAcrossLines.MatchString("x := h.Client().\n\t\tEncrypt(nil)"))
	require.True(t, speedBumpMemberAcrossLines.MatchString("x := h.Client().   \n   Decrypt(nil)"))
	require.False(t, speedBumpMemberAcrossLines.MatchString("x := h.Client()\n\tEncryptAll(nil)"))
	require.True(t, speedBumpStartAcrossLines.MatchString("h.\nEnsureReady()"))
	require.False(t, speedBumpStartAcrossLines.MatchString("// done.\n// EnsureReady is the entry"))
}

func TestStopNeverOpensAFifoAtThePidPath(t *testing.T) {
	isolateRuntime(t)
	short, err := os.MkdirTemp("", "hf")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(short) })
	run := filepath.Join(short, "run")
	require.NoError(t, os.MkdirAll(run, 0o700))
	ln, err := net.Listen("unix", boot.HushAgentSocket(run))
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	pid := filepath.Join(run, "agent.pid")
	require.NoError(t, syscall.Mkfifo(pid, 0o600))
	require.NoError(t, boot.ClaimHushAgent(managed.ModeEmbedded, run))
	type outcome struct {
		stopped bool
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		_, stopped, _, err := retireHushAgent()
		done <- outcome{stopped, err}
	}()
	select {
	case o := <-done:
		require.ErrorIs(t, o.err, errHushAgentStuck)
		require.False(t, o.stopped)
		require.ErrorContains(t, o.err, "pid unknown")
	case <-time.After(5 * time.Second):
		t.Fatal("a fifo at the pid path hung figaro stop")
	}
	fi, statErr := os.Lstat(pid)
	require.NoError(t, statErr)
	require.True(t, fi.Mode()&os.ModeNamedPipe != 0, "the pid path was replaced or removed")
}
