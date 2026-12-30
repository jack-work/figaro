//go:build !linux

package peer

import (
	"syscall"
	"time"
)

func endsWhenUnanswered(time.Duration) func(network, address string, c syscall.RawConn) error {
	return nil
}
