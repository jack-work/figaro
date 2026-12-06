package sdnotify

import (
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	envSocket       = "NOTIFY_SOCKET"
	envWatchdogUSec = "WATCHDOG_USEC"
	envWatchdogPID  = "WATCHDOG_PID"
)

type Notifier struct {
	socket   string
	watchdog time.Duration
}

func Take(getenv func(string) string, unsetenv func(string) error, pid int) *Notifier {
	n := &Notifier{socket: getenv(envSocket)}
	usec, owner := getenv(envWatchdogUSec), getenv(envWatchdogPID)
	for _, k := range []string{envSocket, envWatchdogUSec, envWatchdogPID} {
		_ = unsetenv(k)
	}
	if owner != "" && owner != strconv.Itoa(pid) {
		return n
	}
	if v, err := strconv.ParseInt(usec, 10, 64); err == nil && v > 0 {
		n.watchdog = time.Duration(v) * time.Microsecond
	}
	return n
}

func TakeEnv() *Notifier { return Take(os.Getenv, os.Unsetenv, os.Getpid()) }

func (n *Notifier) Active() bool { return n != nil && n.socket != "" }

func (n *Notifier) Watchdog() time.Duration {
	if !n.Active() {
		return 0
	}
	return n.watchdog
}

func (n *Notifier) Send(lines ...string) error {
	c, err := n.dial()
	if c == nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(strings.Join(lines, "\n")))
	return err
}

func (n *Notifier) SendAndWait(lines ...string) error {
	c, err := n.dial()
	if c == nil {
		return err
	}
	defer c.Close()
	if _, err := c.Write([]byte(strings.Join(lines, "\n"))); err != nil {
		return err
	}
	return barrier(c, 5*time.Second)
}

func (n *Notifier) dial() (*net.UnixConn, error) {
	if !n.Active() {
		return nil, nil
	}
	addr := n.socket
	if addr[0] == '@' {
		addr = "\x00" + addr[1:]
	}
	return net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
}
