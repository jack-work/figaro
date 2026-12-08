//go:build !linux && !darwin && !windows

package boot

import (
	"errors"
	"net"
)

var errNoPeerCred = errors.New("peer credentials are not available on this platform")

func peerUID(net.Conn) (int, error) { return 0, errNoPeerCred }
