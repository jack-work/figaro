//go:build unix

package sdnotify

import (
	"errors"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func barrier(c *net.UnixConn, within time.Duration) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	raw, err := c.SyscallConn()
	if err != nil {
		w.Close()
		return err
	}
	var serr error
	err = raw.Write(func(fd uintptr) bool {
		serr = unix.Sendmsg(int(fd), []byte("BARRIER=1"), unix.UnixRights(int(w.Fd())), nil, 0)
		return serr != unix.EAGAIN
	})
	w.Close()
	if err = errors.Join(err, serr); err != nil {
		return err
	}
	_ = r.SetReadDeadline(time.Now().Add(within))
	_, err = io.Copy(io.Discard, r)
	return err
}
