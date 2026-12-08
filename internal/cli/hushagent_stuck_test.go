//go:build !windows

package cli

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/jack-work/hush/managed"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/boot"
)

func TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown(t *testing.T) {
	isolateRuntime(t)
	run := filepath.Join(t.TempDir(), "run")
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
	t.Cleanup(func() { named.Process.Kill(); named.Wait() })
	pidPath := filepath.Join(run, "agent.pid")
	require.NoError(t, os.WriteFile(pidPath, []byte(strconv.Itoa(named.Process.Pid)), 0o600))
	require.NoError(t, boot.ClaimHushAgent(managed.ModeEmbedded, run))

	_, stopped, _, err := retireHushAgent()

	require.ErrorIs(t, err, errHushAgentStuck)
	require.False(t, stopped)
	require.ErrorContains(t, err, strconv.Itoa(named.Process.Pid))
	require.ErrorContains(t, err, pidPath)
	require.NoError(t, syscall.Kill(named.Process.Pid, 0), "the process the pid file names was signalled")
}
