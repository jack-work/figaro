package daemon

import (
	"os"
	"syscall"
)

func exitBySignal(sig syscall.Signal) { os.Exit(128 + int(sig)) }
