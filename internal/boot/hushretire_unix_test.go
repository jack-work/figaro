//go:build !windows

package boot

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	refuse   atomic.Bool
	conns    int
	lockMu   sync.Mutex
	lockOpen bool
	finished chan struct{}
	hook     atomic.Pointer[func()]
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
	a := &oldAgent{dir: dir, ln: ln, lock: lock, lockOpen: true, obey: obey, silent: silent, finished: make(chan struct{})}
	go a.serve()
	t.Cleanup(func() {
		ln.Close()
		a.lockMu.Lock()
		defer a.lockMu.Unlock()
		a.lockOpen = false
		lock.Close()
	})
	return a
}

func (a *oldAgent) serve() {
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		a.mu.Lock()
		a.conns++
		a.mu.Unlock()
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
			if h := a.hook.Load(); h != nil {
				(*h)()
			}
			refused := a.refuse.Load()
			json.NewEncoder(c).Encode(map[string]any{"ok": !refused})
			if req.Op == "shutdown" && a.obey && !refused {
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
	a.lockMu.Lock()
	defer a.lockMu.Unlock()
	if a.lockOpen {
		syscall.Flock(int(a.lock.Fd()), syscall.LOCK_UN)
	}
	close(a.finished)
}

func (a *oldAgent) connections() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conns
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

func TestOurOwnOldAgentInADirOthersCanReadIsStillAskedToShutDown(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	if err := os.Chmod(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	isolatedClaim(t, oldDir)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("our own old agent in an open dir stopped the start (calls %d): %v", calls, err)
	}
	if ops := old.received(); len(ops) != 1 || ops[0] != "shutdown" {
		t.Fatalf("our own old agent was sent %v, want one shutdown request", ops)
	}
}

type recordedLogs struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (r *recordedLogs) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *recordedLogs) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func captureLogs(t *testing.T) *recordedLogs {
	t.Helper()
	rec := &recordedLogs{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(rec, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return rec
}

func TestAnOldAgentInADirWeDoNotOwnIsLeftAloneAndTheStartSaysSo(t *testing.T) {
	shortRetireWait(t)
	logs := captureLogs(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	isolatedClaim(t, oldDir)
	own := ownUID
	t.Cleanup(func() { ownUID = own })
	ownUID = func() int { return os.Getuid() + 1 }
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("a foreign old dir stopped the start (calls %d): %v", calls, err)
	}
	if ops := old.received(); len(ops) != 0 {
		t.Fatalf("an agent in a dir we do not own was sent %v", ops)
	}
	if !strings.Contains(logs.String(), "not ours") {
		t.Fatalf("the start skipped an old agent without saying so: %q", logs.String())
	}
}

func TestAnOldAgentRunByAnotherUserIsNotTalkedTo(t *testing.T) {
	shortRetireWait(t)
	logs := captureLogs(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	isolatedClaim(t, oldDir)
	own := expectedPeerUID
	t.Cleanup(func() { expectedPeerUID = own })
	expectedPeerUID = func() int { return os.Getuid() + 1 }
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("a foreign old agent stopped the start (calls %d): %v", calls, err)
	}
	if ops := old.received(); len(ops) != 0 {
		t.Fatalf("an agent run by another user was sent %v", ops)
	}
	if !strings.Contains(logs.String(), "not run by this user") {
		t.Fatalf("the start skipped a foreign agent without saying so: %q", logs.String())
	}
}

func TestARefusedRetirementKeepsTheClaimAndStartsNothing(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	startOldAgent(t, oldDir, false, false)
	isolatedClaim(t, oldDir)
	started := 0
	for i := 0; i < 3; i++ {
		if err := ensureStarted(context.Background(), func() error { started++; return nil }, true, newDir); err == nil {
			t.Fatal("a refused retirement let a start through")
		}
	}
	if started != 0 {
		t.Fatalf("%d new agents were started next to the old one", started)
	}
	if _, err := os.Stat(HushClaimPath()); err != nil {
		t.Fatalf("the claim naming the old agent was lost: %v", err)
	}
}

func TestAnOldAgentWithAFifoPidFileRefusesTheStartInsteadOfHangingIt(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(oldDir, "agent.pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", HushAgentSocket(oldDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var req struct{}
			json.NewDecoder(c).Decode(&req)
			json.NewEncoder(c).Encode(map[string]any{"ok": true})
			c.Close()
		}
	}()
	isolatedClaim(t, oldDir)
	done := make(chan error, 1)
	go func() {
		done <- ensureStarted(context.Background(), func() error { return nil }, true, newDir)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an old agent whose exit cannot be shown was taken for gone")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a fifo in place of the old agent's pid file hung the start")
	}
}

func TestAPidFileIsOpenedOnlyWhenItIsRegularOursAndPrivate(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := openOwnPidFile(good); err != nil {
		t.Fatalf("a regular private file of ours was refused: %v", err)
	} else {
		f.Close()
	}
	loose := filepath.Join(dir, "loose")
	if err := os.WriteFile(loose, []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := openOwnPidFile(loose); err == nil {
		t.Fatal("a pid file others can write was opened")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openOwnPidFile(link); err == nil {
		t.Fatal("a symlink was followed")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() { _, err := openOwnPidFile(fifo); opened <- err }()
	select {
	case err := <-opened:
		if err == nil {
			t.Fatal("a fifo was opened as a pid file")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("opening a fifo blocked")
	}
	own := ownUID
	t.Cleanup(func() { ownUID = own })
	ownUID = func() int { return os.Getuid() + 1 }
	if _, err := openOwnPidFile(good); err == nil {
		t.Fatal("a file owned by someone else was opened as ours")
	}
}

func TestTheCheckAndTheShutdownRequestShareOneConnection(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	isolatedClaim(t, oldDir)
	if err := ensureStarted(context.Background(), func() error { return nil }, true, newDir); err != nil {
		t.Fatal(err)
	}
	if n := old.connections(); n != 1 {
		t.Fatalf("the old agent saw %d connections; the peer check and the request must share one", n)
	}
}

func TestAnOldAgentThatRefusesTheShutdownKeepsTheClaimAndRefusesTheStart(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	old.refuse.Store(true)
	isolatedClaim(t, oldDir)
	started := 0
	err := ensureStarted(context.Background(), func() error { started++; return nil }, true, newDir)
	if err == nil || !strings.Contains(err.Error(), "did not accept") {
		t.Fatalf("a refused shutdown did not refuse the start: %v", err)
	}
	if started != 0 {
		t.Fatal("a new agent was started next to an agent that refused to shut down")
	}
	if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
		t.Fatalf("a refused shutdown lost the claim: %v", statErr)
	}
}

func TestAnAcceptedShutdownWithALoosePidFileOfOursWaitsForTheLockAndThenProceeds(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	old := startOldAgent(t, oldDir, true, false)
	if err := os.Chmod(filepath.Join(oldDir, "agent.pid"), 0o666); err != nil {
		t.Fatal(err)
	}
	isolatedClaim(t, oldDir)
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("a loose pid file of ours stopped the start after the agent exited (calls %d): %v", calls, err)
	}
	select {
	case <-old.finished:
	default:
		t.Fatal("the start proceeded before the old agent had exited")
	}
}

func holdOldAgentLockWithNoSocket(t *testing.T, dir string) *os.File {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "agent.pid"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	f.WriteString(strconv.Itoa(os.Getpid()))
	t.Cleanup(func() { f.Close() })
	return f
}

func TestARefusedDialDoesNotDropTheClaimWhileTheOldAgentStillHoldsItsLock(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	lock := holdOldAgentLockWithNoSocket(t, oldDir)
	isolatedClaim(t, oldDir)
	var started atomic.Int64
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			errs <- ensureStarted(context.Background(), func() error { started.Add(1); return nil }, true, newDir)
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err == nil {
			t.Fatal("a start raced past an old agent that still holds its lock")
		}
	}
	if n := started.Load(); n != 0 {
		t.Fatalf("%d new agents started while the old agent still held its lock", n)
	}
	if _, err := os.Stat(HushClaimPath()); err != nil {
		t.Fatalf("the claim was dropped while the old agent still held its lock: %v", err)
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err := ensureStarted(context.Background(), func() error { started.Add(1); return nil }, true, newDir); err != nil || started.Load() != 1 {
		t.Fatalf("the start did not go on once the old agent let go (started %d): %v", started.Load(), err)
	}
	if _, err := os.Stat(HushClaimPath()); !os.IsNotExist(err) {
		t.Fatal("the claim stayed after the old agent was gone")
	}
}

func TestARefusedDialWaitsForTheOldAgentsLockAndThenStarts(t *testing.T) {
	wait := hushRetireWait
	hushRetireWait = 3 * time.Second
	t.Cleanup(func() { hushRetireWait = wait })
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	lock := holdOldAgentLockWithNoSocket(t, oldDir)
	isolatedClaim(t, oldDir)
	unlocked := make(chan struct{})
	time.AfterFunc(300*time.Millisecond, func() { syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); close(unlocked) })
	defer func() { <-unlocked }()
	start := time.Now()
	calls := 0
	if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
		t.Fatalf("the start did not go on after the old agent let go (calls %d): %v", calls, err)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Fatal("the start did not wait for the old agent's lock")
	}
}

func makePidPathOfKind(t *testing.T, dir, kind string) string {
	t.Helper()
	pid := filepath.Join(dir, "agent.pid")
	switch kind {
	case "fifo":
		if err := syscall.Mkfifo(pid, 0o600); err != nil {
			t.Fatal(err)
		}
	case "symlink":
		target := filepath.Join(dir, "elsewhere")
		if err := os.WriteFile(target, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, pid); err != nil {
			t.Fatal(err)
		}
	case "directory":
		if err := os.Mkdir(pid, 0o700); err != nil {
			t.Fatal(err)
		}
	case "socket":
		ln, err := net.Listen("unix", pid)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
	default:
		t.Fatalf("unknown kind %q", kind)
	}
	return pid
}

func TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched(t *testing.T) {
	for _, dialRefused := range []bool{true, false} {
		for _, kind := range []string{"fifo", "symlink", "directory", "socket"} {
			name := kind + "/accepted-shutdown"
			if dialRefused {
				name = kind + "/refused-dial"
			}
			t.Run(name, func(t *testing.T) {
				shortRetireWait(t)
				oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
				var live *oldAgent
				if dialRefused {
					if err := os.MkdirAll(oldDir, 0o700); err != nil {
						t.Fatal(err)
					}
				} else {
					live = startOldAgent(t, oldDir, true, false)
					if err := os.Remove(filepath.Join(oldDir, "agent.pid")); err != nil {
						t.Fatal(err)
					}
				}
				pid := makePidPathOfKind(t, oldDir, kind)
				isolatedClaim(t, oldDir)
				started := 0
				begin := time.Now()
				done := make(chan error, 1)
				go func() {
					done <- ensureStarted(context.Background(), func() error { started++; return nil }, true, newDir)
				}()
				var err error
				select {
				case err = <-done:
				case <-time.After(5 * time.Second):
					t.Fatalf("a %s at the pid path hung the start", kind)
				}
				if err == nil {
					t.Fatalf("a %s at the pid path did not refuse the start", kind)
				}
				for _, want := range []string{pid, kind, "owned by uid", "remove"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("the refusal does not say %q: %v", want, err)
					}
				}
				if strings.Contains(err.Error(), "hush down") {
					t.Fatalf("the refusal suggests hush down where it cannot help: %v", err)
				}
				if started != 0 {
					t.Fatal("an agent was started although the old agent's pid path is not a regular file of ours")
				}
				if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
					t.Fatalf("the refusal dropped the claim: %v", statErr)
				}
				if _, statErr := os.Lstat(pid); statErr != nil {
					t.Fatalf("the pid path was removed or changed: %v", statErr)
				}
				if time.Since(begin) > 4*time.Second {
					t.Fatal("the refusal was not prompt")
				}
				if strings.Contains(err.Error(), "of this user (uid") {
					t.Fatalf("a path owned by us is described as if it were someone else's: %v", err)
				}
				if live != nil {
					if ops := live.received(); len(ops) != 0 {
						t.Fatalf("a start that refuses sent the live old agent %v", ops)
					}
					if !hushAgentAnswers(oldDir) {
						t.Fatal("the live old agent no longer answers after a start that refused")
					}
					select {
					case <-live.finished:
						t.Fatal("a start that refused stopped the live old agent")
					default:
					}
				}
			})
		}
	}
}

func TestARegularPidFileOwnedBySomeoneElseIsRefusedByTheCheck(t *testing.T) {
	dir := shortTempDir(t)
	pid := filepath.Join(dir, "agent.pid")
	if err := os.WriteFile(pid, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseAPidPathThatIsNotOurRegularFile("sock", "run", pid); err != nil {
		t.Fatalf("a regular file of ours was refused: %v", err)
	}
	own := ownUID
	t.Cleanup(func() { ownUID = own })
	ownUID = func() int { return os.Getuid() + 1 }
	err := refuseAPidPathThatIsNotOurRegularFile("sock", "run", pid)
	if err == nil || !strings.Contains(err.Error(), pid) || !strings.Contains(err.Error(), "regular file") || !strings.Contains(err.Error(), "owned by uid") {
		t.Fatalf("a pid file owned by another user was not refused: %v", err)
	}
	if _, statErr := os.Lstat(pid); statErr != nil {
		t.Fatalf("the check removed the pid file: %v", statErr)
	}
}

func TestWaitingForAnAgentWhosePidPathIsNotOurRegularFileIsUnverifiableNotGone(t *testing.T) {
	for _, kind := range []string{"fifo", "symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := shortTempDir(t)
			makePidPathOfKind(t, dir, kind)
			done := make(chan exitState, 1)
			go func() {
				_, state := awaitHushAgentExit(context.Background(), dir, time.Minute)
				done <- state
			}()
			select {
			case state := <-done:
				if state != agentUnverifiable {
					t.Fatalf("a %s at the pid path was reported as state %d, want unverifiable", kind, state)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("a %s at the pid path hung the wait", kind)
			}
		})
	}
}

func TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o644, 0o640, 0o666} {
		t.Run(mode.String(), func(t *testing.T) {
			shortRetireWait(t)
			oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
			if err := os.MkdirAll(oldDir, 0o700); err != nil {
				t.Fatal(err)
			}
			holder := startWaitHolder(t, oldDir)
			if err := os.Chmod(filepath.Join(oldDir, "agent.pid"), mode); err != nil {
				t.Fatal(err)
			}
			isolatedClaim(t, oldDir)
			var started atomic.Int64
			err := ensureStarted(context.Background(), func() error { started.Add(1); return nil }, true, newDir)
			if err == nil || !strings.Contains(err.Error(), "still alive") || !strings.Contains(err.Error(), filepath.Join(oldDir, "agent.pid")) {
				t.Fatalf("a start did not refuse over a live holder of a %s pid file: %v", mode, err)
			}
			if n := started.Load(); n != 0 {
				t.Fatalf("%d agents were started over a live holder of a %s pid file", n, mode)
			}
			holderPid := strconv.Itoa(holder.cmd.Process.Pid)
			if mode&0o077 == 0 && !strings.Contains(err.Error(), "pid "+holderPid) {
				t.Fatalf("the refusal for a private pid file does not name the holder's pid %s: %v", holderPid, err)
			}
			if mode&0o077 != 0 && (strings.Contains(err.Error(), "pid "+holderPid) || !strings.Contains(err.Error(), "pid unknown")) {
				t.Fatalf("the refusal believed the contents of a pid file others can write: %v", err)
			}
			if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
				t.Fatalf("the claim was dropped while a live agent holds the lock: %v", statErr)
			}
			holder.cmd.Process.Kill()
			<-holder.done
			if err := ensureStarted(context.Background(), func() error { started.Add(1); return nil }, true, newDir); err != nil || started.Load() != 1 {
				t.Fatalf("the start did not go on once the holder was gone (started %d): %v", started.Load(), err)
			}
			if _, statErr := os.Stat(HushClaimPath()); !os.IsNotExist(statErr) {
				t.Fatal("the claim stayed after the old agent was gone")
			}
		})
	}
}

func TestARefusedDialWithALooseOwnPidFileAndNoHolderIsTakenForGone(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o666} {
		t.Run(mode.String(), func(t *testing.T) {
			shortRetireWait(t)
			oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
			if err := os.MkdirAll(oldDir, 0o700); err != nil {
				t.Fatal(err)
			}
			pid := filepath.Join(oldDir, "agent.pid")
			if err := os.WriteFile(pid, []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(pid, mode); err != nil {
				t.Fatal(err)
			}
			isolatedClaim(t, oldDir)
			calls := 0
			if err := ensureStarted(context.Background(), func() error { calls++; return nil }, true, newDir); err != nil || calls != 1 {
				t.Fatalf("a loose pid file nobody holds stopped the start (calls %d): %v", calls, err)
			}
		})
	}
}

func TestAnUntrustedPidFileRefusalKeepsTheClaimAndSaysItIsNotARegularFileOfOurs(t *testing.T) {
	shortRetireWait(t)
	oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
	startOldAgent(t, oldDir, false, false)
	if err := os.Remove(filepath.Join(oldDir, "agent.pid")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(oldDir, "agent.pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	isolatedClaim(t, oldDir)
	started := 0
	err := ensureStarted(context.Background(), func() error { started++; return nil }, true, newDir)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") || strings.Contains(err.Error(), "hush down") {
		t.Fatalf("the refusal for a pid file that is not ours is wrong: %v", err)
	}
	if started != 0 {
		t.Fatal("an agent was started although the old agent's pid file cannot be shown to be gone")
	}
	if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
		t.Fatalf("the refusal dropped the claim: %v", statErr)
	}
}

func TestARefusedDialNeverStartsOverARealHolderOfAPidFileWeCannotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read any file, so a pid file without an owner read bit cannot be made unreadable here")
	}
	for _, mode := range []os.FileMode{0o200, 0o000} {
		t.Run(mode.String(), func(t *testing.T) {
			shortRetireWait(t)
			oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
			if err := os.MkdirAll(oldDir, 0o700); err != nil {
				t.Fatal(err)
			}
			holder := startWaitHolder(t, oldDir)
			if err := os.Chmod(filepath.Join(oldDir, "agent.pid"), mode); err != nil {
				t.Fatal(err)
			}
			isolatedClaim(t, oldDir)
			var started atomic.Int64
			err := ensureStarted(context.Background(), func() error { started.Add(1); return nil }, true, newDir)
			if err == nil || !strings.Contains(err.Error(), "cannot be opened to check whether the agent still holds its lock") {
				t.Fatalf("a start did not refuse over a live holder of an unreadable pid file (%s): %v", mode, err)
			}
			if strings.Contains(err.Error(), "hush down") {
				t.Fatalf("the refusal suggests hush down where it cannot help: %v", err)
			}
			if started.Load() != 0 {
				t.Fatal("an agent was started over a live holder of an unreadable pid file")
			}
			if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
				t.Fatalf("the refusal dropped the claim: %v", statErr)
			}
			holder.cmd.Process.Kill()
			<-holder.done
		})
	}
}

func TestAnyKindOfPidPathIsNamedByItsKind(t *testing.T) {
	err := refuseAPidPathThatIsNotOurRegularFile("sock", "run", "/dev/null")
	if err == nil || !strings.Contains(err.Error(), "a device") {
		t.Fatalf("a device at the pid path was not named as one: %v", err)
	}
	dir := shortTempDir(t)
	pid := makePidPathOfKind(t, dir, "socket")
	err = refuseAPidPathThatIsNotOurRegularFile("sock", "run", pid)
	if err == nil || !strings.Contains(err.Error(), "a socket") {
		t.Fatalf("a socket at the pid path was not named as one: %v", err)
	}
}

func TestNothingIsOpenedBeforeThePidPathIsKnownToBeOurRegularFile(t *testing.T) {
	for _, kind := range []string{"fifo", "symlink", "directory", "socket"} {
		t.Run(kind, func(t *testing.T) {
			dir := shortTempDir(t)
			makePidPathOfKind(t, dir, kind)
			var opens atomic.Int64
			prev := openPidPath
			openPidPath = func(path string, mode int, perm uint32) (int, error) {
				opens.Add(1)
				return prev(path, mode, perm)
			}
			t.Cleanup(func() { openPidPath = prev })
			awaitHushAgentExit(context.Background(), dir, time.Millisecond)
			waitOutHushHolder(context.Background(), dir, time.Millisecond)
			HushAgentPidText(dir)
			olderAgentRefusal(HushAgentSocket(dir), "run", "unknown", "why")
			if n := opens.Load(); n != 0 {
				t.Fatalf("a %s at the pid path was opened %d times before it was known to be a regular file of ours", kind, n)
			}
		})
	}
	t.Run("owned by someone else", func(t *testing.T) {
		dir := shortTempDir(t)
		if err := os.WriteFile(filepath.Join(dir, "agent.pid"), []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		own := ownUID
		ownUID = func() int { return os.Getuid() + 1 }
		var opens atomic.Int64
		prev := openPidPath
		openPidPath = func(path string, mode int, perm uint32) (int, error) {
			opens.Add(1)
			return prev(path, mode, perm)
		}
		t.Cleanup(func() { ownUID = own; openPidPath = prev })
		awaitHushAgentExit(context.Background(), dir, time.Millisecond)
		waitOutHushHolder(context.Background(), dir, time.Millisecond)
		HushAgentPidText(dir)
		if n := opens.Load(); n != 0 {
			t.Fatalf("a regular file owned by someone else was opened %d times", n)
		}
	})
	dir := shortTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "agent.pid"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int64
	prev := openPidPath
	openPidPath = func(path string, mode int, perm uint32) (int, error) {
		opens.Add(1)
		return prev(path, mode, perm)
	}
	t.Cleanup(func() { openPidPath = prev })
	HushAgentPidText(dir)
	if opens.Load() == 0 {
		t.Fatal("the hook counts nothing: a regular pid file was read without being opened")
	}
}

func TestAPathSwappedBetweenTheCheckAndTheOpenIsStillSafe(t *testing.T) {
	for _, swapTo := range []string{"fifo", "symlink"} {
		t.Run(swapTo, func(t *testing.T) {
			dir := shortTempDir(t)
			pid := filepath.Join(dir, "agent.pid")
			target := filepath.Join(dir, "elsewhere")
			if err := os.WriteFile(target, []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pid, []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
			prev := openPidPath
			openPidPath = func(path string, mode int, perm uint32) (int, error) {
				os.Remove(pid)
				switch swapTo {
				case "fifo":
					syscall.Mkfifo(pid, 0o600)
				case "symlink":
					os.Symlink(target, pid)
				}
				return prev(path, mode, perm)
			}
			t.Cleanup(func() { openPidPath = prev })
			type result struct {
				f   *os.File
				err error
			}
			done := make(chan result, 1)
			go func() {
				f, err := openPidFile(pid, false)
				done <- result{f, err}
			}()
			select {
			case r := <-done:
				if r.f != nil {
					r.f.Close()
				}
				if r.err == nil {
					t.Fatalf("a %s swapped in between the check and the open was opened as a pid file", swapTo)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("a %s swapped in between the check and the open hung the open", swapTo)
			}
		})
	}
}

func TestAStartThatWillRefuseForAnUnreadablePidFileSendsTheOldAgentNothing(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can open any file, so a pid file without an owner read bit cannot be made unreadable here")
	}
	for _, mode := range []os.FileMode{0o200, 0o000} {
		t.Run(mode.String(), func(t *testing.T) {
			shortRetireWait(t)
			oldDir, newDir := filepath.Join(shortTempDir(t), "old"), filepath.Join(t.TempDir(), "new")
			old := startOldAgent(t, oldDir, true, false)
			if err := os.Chmod(filepath.Join(oldDir, "agent.pid"), mode); err != nil {
				t.Fatal(err)
			}
			isolatedClaim(t, oldDir)
			started := 0
			err := ensureStarted(context.Background(), func() error { started++; return nil }, true, newDir)
			if err == nil || !strings.Contains(err.Error(), "cannot be opened to check whether the agent still holds its lock") {
				t.Fatalf("an unreadable pid file did not refuse the start: %v", err)
			}
			if started != 0 {
				t.Fatal("an agent was started next to a live old agent")
			}
			if ops := old.received(); len(ops) != 0 {
				t.Fatalf("a start that refuses sent the live old agent %v", ops)
			}
			if !hushAgentAnswers(oldDir) {
				t.Fatal("the live old agent no longer answers after a start that refused")
			}
			select {
			case <-old.finished:
				t.Fatal("a start that refused stopped the live old agent")
			default:
			}
			if _, statErr := os.Stat(HushClaimPath()); statErr != nil {
				t.Fatalf("the refusal dropped the claim: %v", statErr)
			}
		})
	}
}
