//go:build unix

package cli

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

const rigCommandLimit = 5 * time.Minute

const rigKillWait = 5 * time.Second

func limitedCommand(t testing.TB, name string, args ...string) *exec.Cmd {
	t.Helper()
	return limitedCommandFor(t, rigCommandLimit, name, args...)
}

func limitedCommandFor(t testing.TB, limit time.Duration, name string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	c := exec.CommandContext(ctx, name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		return c.Process.Kill()
	}
	c.WaitDelay = rigKillWait
	return c
}
