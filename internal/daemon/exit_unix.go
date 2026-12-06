//go:build !windows

package daemon

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

func exitBySignal(sig syscall.Signal) {
	signal.Reset(sig)
	_ = syscall.Kill(os.Getpid(), sig)
	time.Sleep(time.Second)
	os.Exit(128 + int(sig))
}
