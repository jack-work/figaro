//go:build linux

package local

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/sandbox"
)

const (
	oomDaemonEnv = "FIGARO_TEST_OOM_DAEMON_SCORE"
	oomPTYEnv    = "FIGARO_TEST_OOM_PTY"
	oomBoxEnv    = "FIGARO_TEST_OOM_IN_BOX"
	oomAloneEnv  = "FIGARO_TEST_OOM_ALONE"
)

// Not a test: the daemon TestToolsOutscoreTheirDaemonForTheOOMKiller runs at
// the row's score, so that the test process keeps its own.
func TestOOMDaemonHelper(t *testing.T) {
	score := os.Getenv(oomDaemonEnv)
	if score == "" {
		t.Skip("helper process only")
	}
	const own = "/proc/self/oom_score_adj"
	if err := os.WriteFile(own, []byte(score), 0o644); err != nil {
		t.Fatal(err)
	}
	const command = `read -r v <` + own + `; echo "tool=$v"; (bash -c 'read -r v <` + own + `; echo "grandchild=$v"')`
	var out string
	if os.Getenv(oomAloneEnv) != "" {
		argv := toolArgv(command)
		b, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		out = string(b)
	} else {
		box, err := Provider{Host: NewHost(DefaultTTL), InBox: os.Getenv(oomBoxEnv) != ""}.Open(context.Background(), sandbox.Spec{Figaro: "a", Workspace: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		_, out = run(t, box, sandbox.ExecRequest{Command: command, PTY: os.Getenv(oomPTYEnv) != ""})
	}
	after, err := os.ReadFile(own)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s\ndaemon=%s\n", out, after)
}

// At the unit's MemoryMax the kernel must find a tool worth more than the
// daemon, however small the tools are, and never the daemon.
func TestToolsOutscoreTheirDaemonForTheOOMKiller(t *testing.T) {
	for _, tt := range []struct {
		name         string
		daemon, tool int

		pty, inBox, alone bool
	}{
		{name: "pipe", daemon: 500, tool: 800},
		{name: "pty", daemon: 500, tool: 800, pty: true},
		{name: "alone, with no write by the daemon after the start", daemon: 500, tool: 800, alone: true},
		{name: "box server", daemon: 500, tool: 800, inBox: true},
		{name: "capped", daemon: 900, tool: 1000},
		{name: "already at the cap", daemon: 1000, tool: 1000},
		{name: "already at the cap, pty", daemon: 1000, tool: 1000, pty: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOOMDaemonHelper$")
			cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", oomDaemonEnv, tt.daemon))
			if tt.pty {
				cmd.Env = append(cmd.Env, oomPTYEnv+"=1")
			}
			if tt.alone {
				cmd.Env = append(cmd.Env, oomAloneEnv+"=1")
			}
			if tt.inBox {
				cmd.Env = append(cmd.Env, oomBoxEnv+"=1")
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got := strings.ReplaceAll(string(out), "\r", "")
			for _, want := range []string{
				fmt.Sprintf("tool=%d\n", tt.tool),
				fmt.Sprintf("grandchild=%d\n", tt.tool),
				fmt.Sprintf("daemon=%d\n", tt.daemon),
			} {
				if !strings.Contains(got, want) {
					t.Errorf("no %q in:\n%s", want, got)
				}
			}
			if strings.Contains(got, "PTY spawn failed") {
				t.Error("the pty row ran by pipe")
			}
		})
	}
}

// Raising the score may fail, never the tool: each row reads what a plain
// bash -c gives, to the byte.
func TestAToolRunsTheSameWhetherOrNotItsScoreCanBeRaised(t *testing.T) {
	dir := t.TempDir()
	readOnly, notExecutable := filepath.Join(dir, "read-only"), filepath.Join(dir, "not-executable")
	for path, mode := range map[string]os.FileMode{readOnly: 0o400, notExecutable: 0o600} {
		if err := os.WriteFile(path, []byte("200\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, score := range []struct{ name, path string }{
		{"raised", oomScoreAdj},
		{"write refused", readOnly},
		{"unreadable", filepath.Join(dir, "missing", "oom_score_adj")},
	} {
		for _, tt := range []struct {
			name, command string
			env           map[string]string
			exit          int
			out           string
		}{
			{name: "stdout and exit code", command: "echo out; exit 7", exit: 7, out: "out\n"},
			{name: "stderr and exit code", command: "echo err >&2; exit 7", exit: 7, out: "err\n"},
			{name: "name and arguments", command: `echo "$0 $# $-"`, out: "bash 0 hBc\n"},
			{name: "command not found", command: "figaro-no-such-command", exit: 127, out: "bash: line 1: figaro-no-such-command: command not found\n"},
			{name: "command not executable", command: notExecutable, exit: 126, out: "bash: line 1: " + notExecutable + ": Permission denied\n"},
			{name: "an exported v", command: `echo "${v-unset}"`, env: map[string]string{"v": "keep"}, out: "keep\n"},
			{name: "no v", command: `echo "${v-unset}"`, out: "unset\n"},
			{name: "a PATH without bash", command: "echo out", env: map[string]string{"PATH": "/nonexistent"}, out: "out\n"},
		} {
			t.Run(score.name+"/"+tt.name, func(t *testing.T) {
				orig := oomScoreAdj
				oomScoreAdj = score.path
				t.Cleanup(func() { oomScoreAdj = orig })
				res, out := run(t, open(t, tt.env), sandbox.ExecRequest{Command: tt.command})
				if res.ExitCode != tt.exit || out != tt.out {
					t.Errorf("exit %d, output %q; want exit %d, output %q", res.ExitCode, out, tt.exit, tt.out)
				}
			})
		}
	}
}
