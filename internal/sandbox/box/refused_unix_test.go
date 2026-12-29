//go:build unix

package box

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/sandbox"
)

// deaf lets a server go on after its reading side is shut, as a box does that
// ends a connection once what runs there is done.
type deaf struct {
	*net.UnixConn
	release chan struct{}
}

func (d deaf) Read(p []byte) (int, error) {
	n, err := d.UnixConn.Read(p)
	if errors.Is(err, io.EOF) {
		<-d.release
	}
	return n, err
}

// A box that is about to end a connection takes no more calls on it. The
// refused call goes over a new one, and the command that runs is not lost with
// the old one.
func TestARefusedCallMovesOnAndWhatRunsGoesOn(t *testing.T) {
	ws, release := sockDir(t), make(chan struct{})
	srv, err := NewServer(ws)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir(t), "s")
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	conns := make(chan deaf, 4)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			d := deaf{nc.(*net.UnixConn), release}
			conns <- d
			go srv.serveConn(context.Background(), d)
		}
	}()
	t.Cleanup(func() { ln.Close(); close(release) })
	b, err := Provider{Name: "t", Socket: sock}.Open(context.Background(), sandbox.Spec{Figaro: "fig-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var out sink
	p, err := b.Exec(context.Background(), sandbox.ExecRequest{Command: "until [ -e go ]; do sleep 0.02; done; echo done", OnChunk: out.add})
	if err != nil {
		t.Fatal(err)
	}
	(<-conns).CloseRead()
	if err := b.FS().WriteFile(filepath.Join(ws, "go"), nil, 0o600); err != nil {
		t.Fatalf("the refused call failed: %v", err)
	}
	if len(conns) != 1 {
		t.Errorf("%d new connections", len(conns))
	}
	if res := p.Wait(); res.ExitCode != 0 || strings.TrimSpace(out.String()) != "done" {
		t.Errorf("what ran ended with %d and %q", res.ExitCode, out.String())
	}
	if _, err := os.Stat(filepath.Join(ws, "go")); err != nil {
		t.Error(err)
	}
}

// A connection may end after a command was tracked on it and before its call
// went out. The call then goes over a new connection: the command is no loss
// of the old one.
func TestACommandIsNotLostWithAConnectionThatNeverTookIt(t *testing.T) {
	b := &Box{prov: Provider{Name: "t", Socket: "s"}}
	l := &link{procs: map[string]*proc{}}
	waiting, taken := newProc(b, "h1", nil), newProc(b, "h2", nil)
	l.track("h1", waiting)
	l.track("h2", taken)
	l.accept(taken)
	l.drop(b.prov)
	if res := taken.Wait(); res != lostResult {
		t.Errorf("the command that ran ended with %+v", res)
	}
	if waiting.closed {
		t.Error("the command that was never taken is given up")
	}
	l.accept(waiting)
	if res := waiting.Wait(); res != lostResult {
		t.Errorf("a command taken as the connection fell ended with %+v", res)
	}
}
