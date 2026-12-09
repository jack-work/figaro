//go:build !windows

package boot

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func waitOutHushHolder(ctx context.Context, runtimeDir string, within time.Duration) (held, settled bool, pid string) {
	f, err := openOwnPidFile(filepath.Join(runtimeDir, "agent.pid"))
	if err != nil {
		return false, true, ""
	}
	defer f.Close()
	if lockFree(f) {
		return false, true, ""
	}
	pid = digitsOnly(pidText(f))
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

type exitState int

const (
	agentGone exitState = iota
	agentHeld
	agentUnverifiable
)

func AwaitHushAgentExit(runtimeDir string, within time.Duration) (pid string, held bool) {
	pid, state := awaitHushAgentExit(context.Background(), runtimeDir, within)
	return pid, state != agentGone
}

func awaitHushAgentExit(ctx context.Context, runtimeDir string, within time.Duration) (pid string, state exitState) {
	pidPath := filepath.Join(runtimeDir, "agent.pid")
	f, err := openPidFile(pidPath, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", agentGone
	}
	if err != nil {
		return "unknown", agentUnverifiable
	}
	defer f.Close()
	return awaitLockOf(ctx, f, within)
}

func awaitLockOf(ctx context.Context, f *os.File, within time.Duration) (pid string, state exitState) {
	if f == nil {
		return "", agentGone
	}
	for deadline := time.Now().Add(within); ; {
		if lockFree(f) {
			return "", agentGone
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return trustedPidText(f), agentHeld
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func trustedPidText(f *os.File) string {
	fi, err := f.Stat()
	if err != nil || fi.Mode().Perm()&0o077 != 0 {
		return "unknown"
	}
	return digitsOnly(pidText(f))
}

func HushAgentPidText(runtimeDir string) string {
	f, err := openOwnPidFile(filepath.Join(runtimeDir, "agent.pid"))
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	return digitsOnly(pidText(f))
}

var errNotOurPidFile = errors.New("the pid file is not a regular file this user owns and others cannot read")

func openOwnPidFile(path string) (*os.File, error) {
	return openPidFile(path, true)
}

var openPidPath = syscall.Open

func openPidFile(path string, requirePrivate bool) (*os.File, error) {
	if before, err := os.Lstat(path); err != nil {
		return nil, err
	} else if st, ok := before.Sys().(*syscall.Stat_t); !before.Mode().IsRegular() || !ok || int(st.Uid) != ownUID() {
		return nil, errNotOurPidFile
	}
	fd, err := openPidPath(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != ownUID() || (requirePrivate && fi.Mode().Perm()&0o077 != 0) {
		f.Close()
		return nil, errNotOurPidFile
	}
	return f, nil
}

func pidText(f *os.File) string {
	buf := make([]byte, 64)
	n, _ := f.ReadAt(buf, 0)
	return string(buf[:n])
}

var ownUID = os.Getuid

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
