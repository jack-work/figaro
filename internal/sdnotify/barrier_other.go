//go:build !unix

package sdnotify

import (
	"net"
	"time"
)

func barrier(*net.UnixConn, time.Duration) error { return nil }
