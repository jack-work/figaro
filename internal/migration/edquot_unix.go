//go:build !windows

package migration

import "syscall"

func isEDQUOT(e syscall.Errno) bool { return e == syscall.EDQUOT }
