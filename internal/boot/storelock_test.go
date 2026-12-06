package boot

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// stop and the startup error find an unreachable daemon through this: the
// pid must be readable while the lock is held, and nothing reads as held
// once it is released.
func TestStoreLockOwnerNamesTheHolder(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	if pid, held := StoreLockOwner(); held || pid != 0 {
		t.Fatalf("no lock file: StoreLockOwner = %d, %v", pid, held)
	}
	f, err := os.OpenFile(StoreLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := TryLockFile(f); err != nil {
		t.Fatal(err)
	}
	RecordStoreLockOwner(f, StoreLockAngelus)
	if pid, held := StoreLockOwner(); !held || pid != os.Getpid() {
		t.Fatalf("held lock: StoreLockOwner = %d, %v; want %d, true", pid, held, os.Getpid())
	}
	f.Close()
	if pid, held := StoreLockOwner(); held {
		t.Fatalf("released lock still reads as held by %d", pid)
	}
}

// A build from before roles reads the pid as the first 32 bytes after the
// header, trimmed. During an upgrade the old CLI reads the new daemon's
// record, so the role must not spoil that read.
func TestTheStoreLockRoleLeavesThePidReadableByOlderBuilds(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	f, err := OpenStoreLock(StoreLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !TryStoreLock(f, "doctor  gc\nsecond line") {
		t.Fatal("a free lock was refused")
	}
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 16)
	if pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n]))); err != nil || pid != os.Getpid() {
		t.Fatalf("the older read gets %q, want pid %d", buf[:n], os.Getpid())
	}
	if pid, role := readStoreLockRecord(f); pid != os.Getpid() || role != "doctor gc second line" {
		t.Fatalf("record reads pid %d role %q", pid, role)
	}
	h := DescribeStoreLockHolder(f)
	if !h.Held || h.Pid != os.Getpid() || h.Role != "doctor gc second line" || h.Angelus() {
		t.Fatalf("holder %+v", h)
	}
}

// Before roles only an angelus wrote a record, so a live pid with no role is
// an angelus from an older build: the first maintenance step after an
// upgrade must stop it.
func TestAnOlderStoreLockRecordIsAnAngelus(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	f, err := OpenStoreLock(StoreLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := TryLockFile(f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 16); err != nil {
		t.Fatal(err)
	}
	h := DescribeStoreLockHolder(f)
	if !h.Held || h.Pid != os.Getpid() || h.Role != "" || !h.Angelus() {
		t.Fatalf("holder %+v", h)
	}
	if pid, held := StoreLockOwner(); !held || pid != os.Getpid() {
		t.Fatalf("owner %d %v", pid, held)
	}
}

func TestClaimStoreNamesTheHolderAndTakesAFreeLock(t *testing.T) {
	state := t.TempDir()
	t.Setenv("FIGARO_STATE_DIR", state)
	root := AriaRoot()
	if StoreLockPathOf(root) != StoreLockPath() {
		t.Fatalf("the live store's lock is %s, the claim takes %s", StoreLockPath(), StoreLockPathOf(root))
	}
	angelus, err := ClaimStore(root, StoreLockAngelus)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ClaimStore(root+"/", "doctor gc")
	var held *StoreHeldError
	if !errors.As(err, &held) || !errors.Is(err, ErrStoreHeld) || !held.Holding.Angelus() {
		t.Fatalf("claim over an angelus: %v", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("pid %d", os.Getpid())) || !strings.Contains(err.Error(), "figaro stop") {
		t.Fatalf("the refusal does not name the holder and the way out: %v", err)
	}
	angelus.Close()
	tool, err := ClaimStore(root, "doctor gc")
	if err != nil {
		t.Fatalf("a released lock was refused: %v", err)
	}
	defer tool.Close()
	if _, err := ClaimStore(root, StoreLockAngelus); err == nil || strings.Contains(err.Error(), "figaro stop") {
		t.Fatalf("claim over a tool: %v", err)
	}
}
