//go:build !windows

package boot

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/hush/managed"
)

type oldAgent struct {
	dir      string
	ln       net.Listener
	lock     *os.File
	mu       sync.Mutex
	ops      []string
	obey     bool
	silent   bool
	finished chan struct{}
}

func startOldAgent(t *testing.T, dir string, obey, silent bool) *oldAgent {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "agent.pid"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	lock.WriteString(strconv.Itoa(os.Getpid()))
	ln, err := net.Listen("unix", HushAgentSocket(dir))
	if err != nil {
		t.Fatal(err)
	}
	a := &oldAgent{dir: dir, ln: ln, lock: lock, obey: obey, silent: silent, finished: make(chan struct{})}
	go a.serve()
	t.Cleanup(func() { ln.Close(); lock.Close() })
	return a
}

func (a *oldAgent) serve() {
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		if a.silent {
			c.Close()
			continue
		}
		var req struct {
			Op string `json:"op"`
		}
		if json.NewDecoder(c).Decode(&req) == nil {
			a.mu.Lock()
			a.ops = append(a.ops, req.Op)
			a.mu.Unlock()
			json.NewEncoder(c).Encode(map[string]any{"ok": true})
			if req.Op == "shutdown" && a.obey {
				go a.exit()
			}
		}
		c.Close()
	}
}

func (a *oldAgent) exit() {
	time.Sleep(100 * time.Millisecond)
	a.ln.Close()
	os.Remove(HushAgentSocket(a.dir))
	syscall.Flock(int(a.lock.Fd()), syscall.LOCK_UN)
	close(a.finished)
}

func (a *oldAgent) received() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.ops...)
}

func isolatedClaim(t *testing.T, claimedDir string) {
	t.Helper()
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	if claimedDir != "" {
		if err := ClaimHushAgent(managed.ModeEmbedded, claimedDir); err != nil {
			t.Fatal(err)
		}
	}
}

func shortRetireWait(t *testing.T) {
	t.Helper()
	wait := hushRetireWait
	hushRetireWait = 400 * time.Millisecond
	t.Cleanup(func() { hushRetireWait = wait })
}

func TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	isolatedClaim(t, oldDir)
	calls := 0
	err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir)
	if err != nil {
		t.Fatalf("the start did not proceed after the old agent drained: %v", err)
	}
	if ops := old.received(); len(ops) != 1 || ops[0] != "shutdown" {
		t.Fatalf("the old agent was sent %v, want one shutdown request", ops)
	}
	select {
	case <-old.finished:
	default:
		t.Fatal("the start proceeded before the old agent had exited")
	}
	if calls != 1 {
		t.Fatalf("ensure ran %d times, want 1", calls)
	}
	if _, err := os.Stat(HushClaimPath()); !os.IsNotExist(err) {
		t.Fatal("the claim naming the old agent was left behind")
	}
}

func TestAnOldAgentThatIgnoresTheShutdownRefusesTheStartNamingIt(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	startOldAgent(t, oldDir, false, false)
	isolatedClaim(t, oldDir)
	calls := 0
	err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir)
	if err == nil {
		t.Fatal("a live old agent that ignored the shutdown did not stop the start")
	}
	for _, want := range []string{strconv.Itoa(os.Getpid()), HushAgentSocket(oldDir), "HUSH_RUNTIME_DIR=" + oldDir + " hush down", "does not signal"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	if calls != 0 {
		t.Fatal("a new agent was started next to the old one")
	}
}

func TestAnOldAgentThatDoesNotAnswerRefusesTheStartNamingIt(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	startOldAgent(t, oldDir, false, true)
	isolatedClaim(t, oldDir)
	err := ensureStarted(context.Background(), func() error { return nil }, true, newDir)
	if err == nil || !strings.Contains(err.Error(), HushAgentSocket(oldDir)) {
		t.Fatalf("an old agent that did not answer did not stop the start: %v", err)
	}
}

func TestAnAgentInTheRuntimeDirItselfIsLeftAlone(t *testing.T) {
	shortRetireWait(t)
	dir := filepath.Join(shortTempDir(t), "run")
	agent := startOldAgent(t, dir, true, false)
	isolatedClaim(t, dir)
	if err := ensureStarted(context.Background(), func() error { return nil }, true, dir); err != nil {
		t.Fatal(err)
	}
	if ops := agent.received(); len(ops) != 0 {
		t.Fatalf("the agent in the runtime dir was sent %v", ops)
	}
}

func TestAStartWithNoClaimAsksNobodyToShutDown(t *testing.T) {
	shortRetireWait(t)
	isolatedClaim(t, "")
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, filepath.Join(t.TempDir(), "run")); err != nil || calls != 1 {
		t.Fatalf("a start with no claim went wrong (calls %d): %v", calls, err)
	}
}

func TestAClaimNamingAnAgentThatIsGoneIsIgnored(t *testing.T) {
	shortRetireWait(t)
	oldDir := filepath.Join(shortTempDir(t), "old")
	isolatedClaim(t, oldDir)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, filepath.Join(t.TempDir(), "run")); err != nil || calls != 1 {
		t.Fatalf("a stale claim stopped the start (calls %d): %v", calls, err)
	}
}
