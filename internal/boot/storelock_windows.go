//go:build windows

package boot

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func TryLockFile(f *os.File) error {
	ol := new(windows.Overlapped)
	return windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, ol,
	)
}

func LockFileBlocking(f *os.File) error {
	ol := new(windows.Overlapped)
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, ol)
}

func StopProcess(pid int) error {
	return fmt.Errorf("pid %d: stopping a process is not supported here; stop the angelus first", pid)
}

func processGone(int) bool { return false }

func processCommand(int) string { return "" }
