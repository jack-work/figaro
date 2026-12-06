package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/boot"
)

func holdStoreLock(t *testing.T) *os.File {
	t.Helper()
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	runtimeDir, err := os.MkdirTemp("", "fl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	t.Setenv("FIGARO_RUNTIME_DIR", runtimeDir)
	f, err := os.OpenFile(boot.StoreLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := boot.TryLockFile(f); err != nil {
		t.Fatal(err)
	}
	boot.RecordStoreLockOwner(f, boot.StoreLockAngelus)
	return f
}

func noticeLines(b *bytes.Buffer) []string {
	if b.Len() == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

// A store lock held by a process that does not answer made the first command
// fail after 20 s with nothing in any log and "still starting" on the client.
// The waiting daemon says who holds it, once, however long it polls.
func TestARefusedStoreLockNamesItsHolderOnce(t *testing.T) {
	holdStoreLock(t)
	var notice bytes.Buffer
	if f, err := lockStoreWithin(context.Background(), 400*time.Millisecond, &notice, incumbentAnswers, nil); err == nil {
		f.Close()
		t.Fatal("took a store lock another handle holds")
	}
	lines := noticeLines(&notice)
	if len(lines) != 1 {
		t.Fatalf("%d notice lines over several polls, want one:\n%s", len(lines), notice.String())
	}
	for _, want := range []string{fmt.Sprintf("pid %d", os.Getpid()), boot.AngelusSocketPath(), "store lock"} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("the notice does not mention %q: %s", want, lines[0])
		}
	}
}

// The usual holder is an old daemon on its way out: the wait ends when it
// lets go, and the notice has still said what the wait was for.
func TestAStoreLockReleasedDuringTheWaitIsTaken(t *testing.T) {
	outgoing := holdStoreLock(t)
	go func() {
		time.Sleep(200 * time.Millisecond)
		outgoing.Close()
	}()
	var notice bytes.Buffer
	f, err := lockStoreWithin(context.Background(), 30*time.Second, &notice, incumbentAnswers, nil)
	if err != nil {
		t.Fatalf("the lock was released and never taken:\n%s", notice.String())
	}
	defer f.Close()
	if len(noticeLines(&notice)) != 1 {
		t.Fatalf("want one notice for the wait, got:\n%s", notice.String())
	}
	if pid, held := boot.StoreLockOwner(); !held || pid != os.Getpid() {
		t.Fatalf("the taken lock records owner %d, held=%v", pid, held)
	}
}

// Two clients starting a daemon at once is ordinary: the loser finds an
// incumbent that answers and stands down. That is not a refusal worth a line.
func TestAnAnsweringIncumbentIsStoodDownForInSilence(t *testing.T) {
	holdStoreLock(t)
	ln, err := net.Listen("unix", boot.AngelusSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	var notice bytes.Buffer
	start := time.Now()
	if f, err := lockStoreWithin(context.Background(), 30*time.Second, &notice, incumbentAnswers, nil); err == nil {
		f.Close()
		t.Fatal("took a store lock another handle holds")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("waited %v on an incumbent that answers", took)
	}
	if notice.Len() != 0 {
		t.Fatalf("an answering incumbent drew a notice: %s", notice.String())
	}
}

func TestAFreeStoreLockIsTakenInSilence(t *testing.T) {
	holdStoreLock(t).Close()
	var notice bytes.Buffer
	f, err := lockStoreWithin(context.Background(), time.Second, &notice, incumbentAnswers, nil)
	if err != nil {
		t.Fatal("a free store lock was refused")
	}
	defer f.Close()
	if notice.Len() != 0 {
		t.Fatalf("a free lock drew a notice: %s", notice.String())
	}
}

// A store the daemon may not open is broken, not owned by another angelus:
// reported as owned, the daemon exited 0 with a misleading line and systemd
// never restarted it.
func TestAStoreLockThatCannotBeOpenedIsAnErrorNotAnOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a mode 000 directory")
	}
	dir := t.TempDir()
	t.Setenv("FIGARO_STATE_DIR", dir)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	f, err := lockStoreWithin(context.Background(), time.Second, io.Discard, incumbentAnswers, nil)
	if err == nil {
		f.Close()
		t.Fatal("took a store lock in a directory it may not open")
	}
	if errors.Is(err, errStoreHeld) || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("want a permission error, not %v", err)
	}
}

type statusLog struct {
	mu   sync.Mutex
	sent []string
}

func (s *statusLog) send(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, msg)
}

func (s *statusLog) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.sent...)
}

func neverAnswers() bool { return false }

// Under a service manager a tool holding the store (a maintenance step, or
// flock(1) by hand, which records nothing) is finishing a job. The daemon
// clients started meanwhile waits for it, says so, and takes the store when
// it lets go, instead of exiting after the handoff and being started again
// by the next call.
func TestUnderAServiceManagerADaemonWaitsOutAToolHoldingTheStore(t *testing.T) {
	for _, role := range []string{"stamped-forks", ""} {
		t.Run("role="+role, func(t *testing.T) {
			holder := holdStoreLock(t)
			if role != "" {
				boot.RecordStoreLockOwner(holder, role)
			} else if err := holder.Truncate(0); err != nil {
				t.Fatal(err)
			}
			const handoff = 200 * time.Millisecond
			go func() {
				time.Sleep(5 * handoff)
				holder.Close()
			}()
			var status statusLog
			var notice bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f, err := lockStoreWithin(ctx, handoff, &notice, neverAnswers, status.send)
			if err != nil {
				t.Fatalf("gave up on a store a tool held for five handoffs: %v\n%s", err, notice.String())
			}
			defer f.Close()
			sent := status.all()
			if len(sent) != 1 || !strings.HasPrefix(sent[0], "waiting for the store lock held by ") {
				t.Fatalf("status sent %q, want one line naming the wait", sent)
			}
			if role != "" && !strings.Contains(sent[0], fmt.Sprintf("pid %d", os.Getpid())) {
				t.Fatalf("status does not name the holder: %q", sent[0])
			}
			if h := boot.StoreLockHeldAt(boot.StoreLockPath()); !h.Angelus() || h.Pid != os.Getpid() {
				t.Fatalf("the taken lock records %+v", h)
			}
		})
	}
}

// An angelus holding the store is another daemon, not a job that ends: the
// handoff stands under a service manager too.
func TestUnderAServiceManagerAnAngelusHolderIsStillHandedOff(t *testing.T) {
	holdStoreLock(t)
	var status statusLog
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f, err := lockStoreWithin(ctx, 200*time.Millisecond, io.Discard, neverAnswers, status.send)
	if err == nil {
		f.Close()
		t.Fatal("took a store lock an angelus holds")
	}
	if !errors.Is(err, errStoreHeld) {
		t.Fatalf("want the handoff, got %v", err)
	}
	if sent := status.all(); len(sent) != 0 {
		t.Fatalf("an angelus holder drew status %q", sent)
	}
}
