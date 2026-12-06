package migration

import "syscall"

func isEDQUOT(e syscall.Errno) bool { return false }
