//go:build linux

package angelus_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/sandbox/box"
	"github.com/jack-work/figaro/internal/sandbox/local"
	"github.com/jack-work/figaro/internal/toolcgroup"
)

func cgroupTree(t *testing.T, name string) *toolcgroup.Tree {
	t.Helper()
	own, err := toolcgroup.ProcCgroupOf(os.Getpid())
	if err != nil {
		t.Skipf("no unified cgroup: %v", err)
	}
	root := filepath.Join(own, fmt.Sprintf("%s-%d-%d", name, os.Getpid(), time.Now().UnixNano()))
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
	return toolcgroup.At(toolcgroup.Mount, root, toolcgroup.NewRegistry(), toolcgroup.Limits{})
}

func serveBoxInCgroups(t *testing.T, name string) servedBox {
	t.Helper()
	tree := cgroupTree(t, name)
	dir, err := os.MkdirTemp("/tmp", "abox")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ws := filepath.Join(dir, "ws")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "exec.sock")
	srv, err := box.NewServer(ws)
	if err != nil {
		t.Fatal(err)
	}
	srv.ScopeCgroups(tree)
	ln, err := box.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return servedBox{sock: sock, ws: ws}
}

func strayRig(t *testing.T) (twoBoxes, string) {
	t.Helper()
	pids := filepath.Join(t.TempDir(), "pids")
	judge, alpha := serveBoxInCgroups(t, "judge"), serveBoxInCgroups(t, "alpha")
	p := &roundsProvider{turns: make(chan []string, 4), rounds: []string{fmt.Sprintf(
		"bg:sleep 300 >/dev/null 2>&1 & echo $! >> %q; setsid sleep 300 >/dev/null 2>&1 & echo $! >> %q", pids, pids)}}
	cfg := fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n[sandbox.boxes.alpha]\nexec = %q\n", judge.sock, alpha.sock)
	r := newRigProviding(t, grantPolicy, cfg, func(string, provider.Knobs) (provider.Provider, error) { return p, nil }, thatWakesFigaros)
	r.a.Sessions.Tools = cgroupTree(t, "host")
	t.Cleanup(func() {
		for _, pid := range readPids(t, pids) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return twoBoxes{grantRig: r, judge: judge, alpha: alpha, p: p}, pids
}

func (b twoBoxes) strays(t *testing.T, id, pids string) (orphan, escapee int) {
	t.Helper()
	before := len(readPids(t, pids))
	b.turn(t, id)
	eventually(t, 10*time.Second, "both strays wrote their pids", func() bool { return len(readPids(t, pids)) >= before+2 })
	got := readPids(t, pids)[before:]
	for _, pid := range got {
		if pidGone(pid, 100*time.Millisecond) {
			t.Fatalf("canary: stray %d is gone before anything reaped it", pid)
		}
	}
	return got[0], got[1]
}

func strayed(t *testing.T, why string, pids ...int) {
	t.Helper()
	for _, pid := range pids {
		if !pidGone(pid, 5*time.Second) {
			t.Errorf("%s: stray %d outlived it", why, pid)
		}
	}
}

func TestAMoveFromTheHostEndsItsOrphansAndEscapees(t *testing.T) {
	b, pids := strayRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	orphan, escapee := b.strays(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "judge")
	inJudge, inJudgeEscapee := b.strays(t, id.FigaroID, pids)
	strayed(t, "the move from the host", orphan, escapee)
	eventually(t, 5*time.Second, "the host, ended through its cgroup, leaves the form", func() bool {
		_, ok := b.unreaped(t, id.FigaroID, "local")
		return !ok
	})
	b.kill(t, id.FigaroID)
	strayed(t, "the kill in judge", inJudge, inJudgeEscapee)
}

func TestAMoveBetweenBoxesEndsTheOldBoxsOrphansAndEscapees(t *testing.T) {
	b, pids := strayRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	orphan, escapee := b.strays(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "alpha")
	inAlpha, inAlphaEscapee := b.strays(t, id.FigaroID, pids)
	strayed(t, "the move to alpha", orphan, escapee)
	b.kill(t, id.FigaroID)
	strayed(t, "the kill in alpha", inAlpha, inAlphaEscapee)
}

func TestKillingAHostAriaEndsItsOrphansAndEscapees(t *testing.T) {
	b, pids := strayRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	orphan, escapee := b.strays(t, id.FigaroID, pids)
	b.kill(t, id.FigaroID)
	strayed(t, "the kill on the host", orphan, escapee)
}

func TestAKillOrMoveAfterARestartEndsWhatTheEarlierDaemonLeftInTheHostCgroup(t *testing.T) {
	for _, how := range []string{"kill", "move to judge"} {
		t.Run(how, func(t *testing.T) {
			b, pids := strayRig(t)
			id, err := b.create(asOwner(), "mock")
			if err != nil {
				t.Fatal(err)
			}
			orphan, escapee := b.strays(t, id.FigaroID, pids)
			tree := b.a.Sessions.Tools
			b.a.Sessions = local.NewHost(local.DefaultTTL)
			b.a.Sessions.Tools = tree
			if how == "kill" {
				b.kill(t, id.FigaroID)
			} else {
				b.move(t, id.FigaroID, "judge")
				b.turn(t, id.FigaroID)
			}
			strayed(t, "the "+how+" after a restart", orphan, escapee)
		})
	}
}

func TestAHostAriaMovedToABoxAndBackStillRunsItsHostTools(t *testing.T) {
	b, pids := strayRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	b.strays(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "judge")
	b.strays(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, nil)
	b.strays(t, id.FigaroID, pids)
}
