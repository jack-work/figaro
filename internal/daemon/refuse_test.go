//go:build !windows

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/activation"
	"github.com/jack-work/jkrpc"
)

type inherited struct {
	path string
	ln   *net.UnixListener
	file *os.File
}

func inheritedSocket(t *testing.T, dir, name string) inherited {
	t.Helper()
	path := filepath.Join(dir, strings.ReplaceAll(name, ":", "-")+".sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	f, err := ln.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return inherited{path: path, ln: ln, file: f}
}

func dialQueued(t *testing.T, path string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func requireEmptyBacklog(t *testing.T, name string, ln *net.UnixListener) {
	t.Helper()
	_ = ln.SetDeadline(time.Now().Add(50 * time.Millisecond))
	if c, err := ln.Accept(); err == nil {
		c.Close()
		t.Fatalf("%s: a queued connection was left for the next start", name)
	}
}

// Every socket systemd passed (the CLI endpoint, the web endpoint, the node endpoint,
// and two unnamed ones) has its queue emptied and answered before a refused
// start exits; one left behind would start the daemon again (carry 7, N2).
func TestRefusalDrainsEveryInheritedFd(t *testing.T) {
	dir := t.TempDir()
	const reason = "the store was not migrated: a test said no"
	names := []string{cliSocketName, webSocketName, nodeSocketName, activation.Unnamed, activation.Unnamed + ":7"}
	socks := map[string]inherited{}
	files := map[string]*os.File{}
	for _, n := range names {
		socks[n] = inheritedSocket(t, dir, n)
		files[n] = socks[n].file
	}

	cli := dialQueued(t, socks[cliSocketName].path)
	id := int64(9)
	if err := jkrpc.NewConn(cli).Send(jkrpc.Message{JSONRPC: "2.0", ID: &id, Method: "angelus.status"}); err != nil {
		t.Fatal(err)
	}
	web := dialQueued(t, socks[webSocketName].path)
	if _, err := io.WriteString(web, "GET /status HTTP/1.1\r\nHost: figaro\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	others := map[string]net.Conn{}
	for _, n := range names[2:] {
		others[n] = dialQueued(t, socks[n].path)
	}

	answerQueued(files, nil, reason)

	_ = cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = web.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := jkrpc.NewConn(cli).Recv()
	if err != nil || msg.Error == nil || msg.Error.Message != reason || msg.ID == nil || *msg.ID != id {
		raw, _ := json.Marshal(msg)
		t.Fatalf("the CLI call was answered %s (err %v)", raw, err)
	}
	resp, err := io.ReadAll(web)
	if err != nil || !strings.HasPrefix(string(resp), "HTTP/1.1 503 ") || !strings.Contains(string(resp), reason) {
		t.Fatalf("the web call was answered %q (err %v)", resp, err)
	}
	for n, c := range others {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if b, err := io.ReadAll(c); err != nil || len(b) != 0 {
			t.Fatalf("%s: read %q (err %v), want the connection closed", n, b, err)
		}
	}
	for _, n := range names {
		requireEmptyBacklog(t, n, socks[n].ln)
	}
}

// Callers that never send are held for the first-request deadline each;
// served one after another they would keep a talking caller and the other
// endpoints waiting for all of them.
func TestRefusalAnswersQueuedCallersConcurrently(t *testing.T) {
	dir := t.TempDir()
	cli := inheritedSocket(t, dir, cliSocketName)
	web := inheritedSocket(t, dir, webSocketName)
	for range 4 {
		dialQueued(t, cli.path)
	}
	talker := dialQueued(t, cli.path)
	id := int64(1)
	if err := jkrpc.NewConn(talker).Send(jkrpc.Message{JSONRPC: "2.0", ID: &id, Method: "angelus.status"}); err != nil {
		t.Fatal(err)
	}
	w := dialQueued(t, web.path)
	if _, err := io.WriteString(w, "GET / HTTP/1.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		answerQueued(map[string]*os.File{cliSocketName: cli.file, webSocketName: web.file}, nil, "no")
	}()
	start := time.Now()
	_ = talker.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := jkrpc.NewConn(talker).Recv(); err != nil {
		t.Fatal(err)
	}
	_ = w.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(w).ReadString('\n')
	if err != nil || !strings.Contains(line, "503") {
		t.Fatalf("web: %q (err %v)", line, err)
	}
	if took := time.Since(start); took > firstRequest/2 {
		t.Fatalf("the talking callers waited %s behind silent ones", took)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*firstRequest+time.Second)
	defer cancel()
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("silent callers held the refusal past their deadline")
	}
}
