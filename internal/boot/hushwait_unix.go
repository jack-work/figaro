//go:build !windows

package boot

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func waitOutHushHolder(ctx context.Context, runtimeDir string, within time.Duration) (held, settled bool, pid string) {
	pidPath := filepath.Join(runtimeDir, "agent.pid")
	fi, err := os.Lstat(pidPath)
	if err != nil || !fi.Mode().IsRegular() {
		return false, true, ""
	}
	f, err := os.Open(pidPath)
	if err != nil {
		return false, true, ""
	}
	defer f.Close()
	if lockFree(f) {
		return false, true, ""
	}
	raw, _ := os.ReadFile(pidPath)
	pid = digitsOnly(string(raw))
	for deadline := time.Now().Add(within); ; {
		if lockFree(f) || hushAgentAnswers(runtimeDir) {
			return true, true, pid
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return true, false, pid
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func AwaitHushAgentExit(runtimeDir string, within time.Duration) (pid string, held bool) {
	return awaitHushAgentExit(context.Background(), runtimeDir, within)
}

func awaitHushAgentExit(ctx context.Context, runtimeDir string, within time.Duration) (pid string, held bool) {
	pidPath := filepath.Join(runtimeDir, "agent.pid")
	fi, err := os.Lstat(pidPath)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(pidPath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	for deadline := time.Now().Add(within); ; {
		if lockFree(f) {
			return "", false
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			raw, _ := os.ReadFile(pidPath)
			return digitsOnly(string(raw)), true
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func lockFree(f *os.File) bool {
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return false
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

func hushAgentAnswers(runtimeDir string) bool {
	conn, err := net.DialTimeout("unix", HushAgentSocket(runtimeDir), time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}
