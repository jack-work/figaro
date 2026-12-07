//go:build !windows

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func shellKey() int {
	if sid, err := unix.Getsid(0); err == nil && sid > 0 {
		return sid
	}
	return os.Getppid()
}
