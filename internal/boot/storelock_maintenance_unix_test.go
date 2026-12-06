//go:build !windows

package boot

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	holderRoleEnv      = "FIGARO_TEST_STORE_HOLDER"
	holderPathEnv      = "FIGARO_TEST_STORE_HOLDER_PATH"
	holderHandoffsEnv  = "FIGARO_TEST_STORE_HOLDER_HANDOFFS"
	holderInheritedEnv = "FIGARO_TEST_STORE_HOLDER_INHERITED"
)

func init() {
	if os.Getenv(holderRoleEnv) != "" {
		runStoreHolder()
		os.Exit(0)
	}
}

// runStoreHolder holds the store lock until its stdin closes. On SIGTERM it
// says "term" and, while handoffs remain, passes its open lock to a child
// before it exits: an angelus re-pulled by a client that won the lock first.
func runStoreHolder() {
	role := os.Getenv(holderRoleEnv)
	handoffs, _ := strconv.Atoi(os.Getenv(holderHandoffsEnv))
	var f *os.File
	if os.Getenv(holderInheritedEnv) == "1" {
		f = os.NewFile(3, "lock")
	} else {
		var err error
		if f, err = OpenStoreLock(os.Getenv(holderPathEnv)); err != nil || TryLockFile(f) != nil {
			fmt.Println("refused")
			os.Exit(1)
		}
	}
	if role == "-older-build" {
		_ = f.Truncate(16)
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 16)
	} else {
		RecordStoreLockOwner(f, role)
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	if os.Getenv(holderInheritedEnv) == "1" {
		os.NewFile(4, "ready").Close()
	}
	fmt.Printf("held %d\n", os.Getpid())
	eof := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(eof)
	}()
	select {
	case <-eof:
		return
	case <-term:
	}
	fmt.Println("term")
	if handoffs == 0 {
		return
	}
	r, w, err := os.Pipe()
	if err != nil {
		os.Exit(1)
	}
	next := exec.Command(os.Args[0])
	next.Env = append(os.Environ(), holderInheritedEnv+"=1", holderHandoffsEnv+"="+strconv.Itoa(handoffs-1))
	next.ExtraFiles = []*os.File{f, w}
	next.Stdin, next.Stdout, next.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := next.Start(); err != nil {
		os.Exit(1)
	}
	w.Close()
	_, _ = io.Copy(io.Discard, r)
}

type storeHolder struct {
	stdin io.WriteCloser
	lines chan string
}

func startStoreHolder(t *testing.T, path, role string, handoffs int) *storeHolder {
	t.Helper()
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), holderRoleEnv+"="+role, holderPathEnv+"="+path, holderHandoffsEnv+"="+strconv.Itoa(handoffs))
	stdin, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	h := &storeHolder{stdin: stdin, lines: make(chan string, 64)}
	t.Cleanup(func() {
		stdin.Close()
		_ = c.Wait()
	})
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			h.lines <- sc.Text()
		}
		close(h.lines)
	}()
	if line := h.next(t); !strings.HasPrefix(line, "held ") {
		t.Fatalf("the holder did not take the lock: %q", line)
	}
	return h
}

func (h *storeHolder) next(t *testing.T) string {
	t.Helper()
	select {
	case line := <-h.lines:
		return line
	case <-time.After(10 * time.Second):
		t.Fatal("the holder said nothing for 10 s")
		return ""
	}
}

func (h *storeHolder) said() []string {
	var out []string
	for {
		select {
		case line, ok := <-h.lines:
			if !ok {
				return out
			}
			out = append(out, line)
		default:
			return out
		}
	}
}

func maintenanceRoot(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "arias")
}

// Tonight's take needed masking because a client re-pulled the daemon
// between the stop and the tool. The helper waits on the lock itself and
// stops whatever angelus holds it, the re-pulled one included.
func TestMaintenanceStopsEveryAngelusThatTakesTheStoreUntilItHoldsIt(t *testing.T) {
	root := maintenanceRoot(t)
	h := startStoreHolder(t, StoreLockPathOf(root), StoreLockAngelus, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var notice bytes.Buffer
	f, err := HoldStoreForMaintenance(ctx, root, "stamped-forks", &notice)
	if err != nil {
		t.Fatalf("maintenance never held the store: %v\n%s", err, notice.String())
	}
	defer f.Close()
	if got := strings.Count(notice.String(), "stopping the angelus"); got != 2 {
		t.Fatalf("%d stops, want one for the first angelus and one for the re-pulled one:\n%s", got, notice.String())
	}
	said := []string{h.next(t), h.next(t), h.next(t)}
	if said[0] != "term" || !strings.HasPrefix(said[1], "held ") || said[2] != "term" {
		t.Fatalf("the holders said %q", said)
	}
	pid, role := readStoreLockRecord(f)
	if pid != os.Getpid() || role != "stamped-forks" {
		t.Fatalf("the held lock records pid %d role %q", pid, role)
	}
}

func TestMaintenanceGivesUpOnAnAngelusThatComesBackEveryTime(t *testing.T) {
	root := maintenanceRoot(t)
	startStoreHolder(t, StoreLockPathOf(root), StoreLockAngelus, 2*maintenanceStops)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var notice bytes.Buffer
	f, err := HoldStoreForMaintenance(ctx, root, "stamped-forks", &notice)
	if err == nil {
		f.Close()
		t.Fatal("held the store through ten re-pulls")
	}
	if !strings.Contains(err.Error(), "as fast as it stops") {
		t.Fatalf("gave up with %v\n%s", err, notice.String())
	}
	if got := strings.Count(notice.String(), "stopping the angelus"); got != maintenanceStops {
		t.Fatalf("%d stops before giving up, want %d", got, maintenanceStops)
	}
}

// A tool holding the store is finishing a job; only an angelus is stopped.
func TestMaintenanceWaitsOnAToolAndNeverSignalsIt(t *testing.T) {
	root := maintenanceRoot(t)
	h := startStoreHolder(t, StoreLockPathOf(root), "doctor gc", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var notice syncBuffer
	got := make(chan error, 1)
	var f *os.File
	go func() {
		var err error
		f, err = HoldStoreForMaintenance(ctx, root, "stamped-forks", &notice)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("returned while a tool held the store: %v", err)
	case <-time.After(time.Second):
	}
	if said := h.said(); len(said) > 0 {
		t.Fatalf("the tool was signalled: %q", said)
	}
	if !strings.Contains(notice.String(), "waiting for it to let go") {
		t.Fatalf("the wait was silent: %q", notice.String())
	}
	h.stdin.Close()
	if err := <-got; err != nil {
		t.Fatalf("the tool let go and the store was not held: %v", err)
	}
	f.Close()
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMaintenanceStopsAnAngelusFromBeforeRoles(t *testing.T) {
	root := maintenanceRoot(t)
	h := startStoreHolder(t, StoreLockPathOf(root), "-older-build", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var notice bytes.Buffer
	f, err := HoldStoreForMaintenance(ctx, root, "stamped-forks", &notice)
	if err != nil {
		t.Fatalf("an older angelus kept the store: %v\n%s", err, notice.String())
	}
	f.Close()
	if line := h.next(t); line != "term" {
		t.Fatalf("the older angelus said %q", line)
	}
}
