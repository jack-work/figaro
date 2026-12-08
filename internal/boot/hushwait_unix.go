//go:build !windows

package boot

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func waitOutHushHolder(runtimeDir string, within time.Duration) (held, settled bool, pid string) {
	pidPath := filepath.Join(runtimeDir, "agent.pid")
	f, err := os.Open(pidPath)
	if err != nil {
		return false, true, ""
	}
	defer f.Close()
	if lockFree(f) {
		return false, true, ""
	}
	raw, _ := os.ReadFile(pidPath)
	pid = strings.TrimSpace(string(raw))
	for deadline := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		if lockFree(f) || hushAgentAnswers(runtimeDir) {
			return true, true, pid
		}
		if time.Now().After(deadline) {
			return true, false, pid
		}
	}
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
