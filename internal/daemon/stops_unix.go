//go:build unix

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

func dieBy(sig os.Signal) {
	signal.Reset(sig)
	if s, ok := sig.(syscall.Signal); ok {
		_ = syscall.Kill(os.Getpid(), s)
	}
	select {}
}
