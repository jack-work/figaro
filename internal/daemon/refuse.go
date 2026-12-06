package daemon

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/activation"
	"github.com/jack-work/jkrpc"
)

// exitRefusedStart is EX_CONFIG. The units carry RestartPreventExitStatus=78,
// so a refused start is not retried in the background; the next call starts
// it again and is refused at once.
const exitRefusedStart = 78

const (
	queueGrace   = 100 * time.Millisecond
	firstRequest = 2 * time.Second
)

// failStart answers every call systemd queued for this start, on every
// inherited socket, then exits. Closing an inherited fd does not empty its
// queue; only accept does, and a queue left behind starts the daemon again.
func failStart(sockets *activation.Sockets, code int, err error) {
	reason := err.Error()
	fmt.Fprintf(os.Stderr, "angelus: %s\n", reason)
	slog.Error("angelus start failed", "err", reason, "exit", code)
	answerQueued(sockets.TakeAll(), sockets.Listening(), reason)
	os.Exit(code)
}

func answerQueued(files map[string]*os.File, listening map[string]net.Listener, reason string) {
	var wg sync.WaitGroup
	for name, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drainSocket(name, f, reason)
		}()
	}
	for name, ln := range listening {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drainListener(name, ln, reason)
		}()
	}
	wg.Wait()
}

func drainSocket(name string, f *os.File, reason string) {
	ln, err := net.FileListener(f)
	f.Close()
	if err != nil {
		return
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	drainListener(name, ln, reason)
}

func drainListener(name string, ln net.Listener, reason string) {
	defer ln.Close()
	answer := closeConn
	switch name {
	case cliSocketName:
		answer = refuseRPC
	case webSocketName:
		answer = refuseHTTP
	}
	type deadliner interface{ SetDeadline(time.Time) error }
	dl, _ := ln.(deadliner)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		if dl != nil {
			_ = dl.SetDeadline(time.Now().Add(queueGrace))
		}
		c, err := ln.Accept()
		if err != nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			answer(c, reason)
		}()
	}
}

func closeConn(net.Conn, string) {}

func refuseRPC(c net.Conn, reason string) {
	_ = c.SetDeadline(time.Now().Add(firstRequest))
	conn := jkrpc.NewConn(c)
	msg, err := conn.Recv()
	if err != nil || msg.ID == nil {
		return
	}
	_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: msg.ID, Error: &jkrpc.Error{Code: -32000, Message: reason}})
}

func refuseHTTP(c net.Conn, reason string) {
	_ = c.SetDeadline(time.Now().Add(firstRequest))
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil || strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	body := reason + "\n"
	fmt.Fprintf(c, "HTTP/1.1 503 Service Unavailable\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}
