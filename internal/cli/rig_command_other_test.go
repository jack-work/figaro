//go:build !unix

package cli

import (
	"os/exec"
	"testing"
	"time"
)

func limitedCommand(t testing.TB, name string, args ...string) *exec.Cmd {
	t.Helper()
	return exec.Command(name, args...)
}

func limitedCommandFor(t testing.TB, _ time.Duration, name string, args ...string) *exec.Cmd {
	t.Helper()
	return exec.Command(name, args...)
}
