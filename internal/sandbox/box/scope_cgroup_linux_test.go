//go:build linux

package box

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/figaro/internal/toolcgroup"
)

func serveInCgroups(t *testing.T) (served, string) {
	t.Helper()
	own, err := toolcgroup.ProcCgroupOf(os.Getpid())
	if err != nil {
		t.Skipf("no unified cgroup: %v", err)
	}
	root := filepath.Join(own, fmt.Sprintf("boxtest-%d-%d", os.Getpid(), time.Now().UnixNano()))
	dir := filepath.Join(toolcgroup.Mount, root)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("this test's cgroup is not delegated: %v", err)
	}
	t.Cleanup(func() {
		subs, _ := filepath.Glob(filepath.Join(dir, "tools-*"))
		for _, sub := range subs {
			os.WriteFile(filepath.Join(sub, "cgroup.kill"), []byte("1"), 0o644)
			for range 50 {
				if os.Remove(sub) == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		os.Remove(dir)
	})
	sd := sockDir(t)
	ws := filepath.Join(sd, "ws")
	os.Mkdir(ws, 0o755)
	sock := filepath.Join(sd, "s")
	srv, err := NewServer(ws)
	if err != nil {
		t.Fatal(err)
	}
	srv.ScopeCgroups(toolcgroup.At(toolcgroup.Mount, root, toolcgroup.NewRegistry(), toolcgroup.Limits{}))
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Serve(ctx, ln); close(done) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	return served{sock: sock, ws: ws, stop: stop}, dir
}

func runIn(t *testing.T, b *Box, command string) {
	t.Helper()
	p, err := b.Exec(context.Background(), sandbox.ExecRequest{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	p.Wait()
}

func TestAScopesCgroupGoesWhenTheScopeEnds(t *testing.T) {
	s, dir := serveInCgroups(t)
	cg := func(scope string) string { return filepath.Join(dir, "tools-"+scope) }

	reaped := open(t, s, "reaped")
	runIn(t, reaped, "true")
	if _, err := reaped.Sessions().Start(sandbox.ExecRequest{Command: "setsid sleep 300 & sleep 300"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cg("reaped")); err != nil {
		t.Fatalf("canary: the scope ran outside its own cgroup: %v", err)
	}
	if _, contained, err := (Provider{Name: "t", Socket: s.sock}).KillScope(context.Background(), "reaped"); err != nil || !contained {
		t.Fatalf("KillScope: contained %v, err %v", contained, err)
	}
	waitFor(t, "the reaped scope's cgroup to go", func() bool {
		_, err := os.Stat(cg("reaped"))
		return os.IsNotExist(err)
	})

	closed := open(t, s, "closed")
	runIn(t, closed, "true")
	closed.Close()
	waitFor(t, "a closed scope's cgroup to go", func() bool {
		_, err := os.Stat(cg("closed"))
		return os.IsNotExist(err)
	})

	busy := open(t, s, "busy")
	sess, err := busy.Sessions().Start(sandbox.ExecRequest{Command: "sleep 300"})
	if err != nil {
		t.Fatal(err)
	}
	busy.Close()
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(cg("busy")); err != nil {
		t.Fatalf("a closed scope with a running session lost its cgroup: %v", err)
	}
	_ = sess
}
