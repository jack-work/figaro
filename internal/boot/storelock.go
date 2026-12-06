package boot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	storeLockOwnerAt = 16
	storeLockPidSpan = 32
	storeLockRoleMax = 128
)

const StoreLockAngelus = "angelus"

func StoreLockPath() string { return StoreLockPathOf(AriaRoot()) }

func StoreLockPathOf(root string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(root)), ".daemon.lock")
}

func RecordStoreLockOwner(f *os.File, role string) {
	if err := f.Truncate(storeLockOwnerAt); err != nil {
		return
	}
	role = strings.Join(strings.Fields(role), " ")
	if role == "" {
		role = "tool"
	}
	if len(role) > storeLockRoleMax {
		role = role[:storeLockRoleMax]
	}
	rec := fmt.Sprintf("%-*d\n%s\n", storeLockPidSpan-1, os.Getpid(), role)
	_, _ = f.WriteAt([]byte(rec), storeLockOwnerAt)
}

func readStoreLockRecord(f *os.File) (pid int, role string) {
	buf := make([]byte, storeLockPidSpan+storeLockRoleMax+1)
	n, _ := f.ReadAt(buf, storeLockOwnerAt)
	buf = buf[:n]
	head, tail := buf, []byte(nil)
	if len(buf) > storeLockPidSpan {
		head, tail = buf[:storeLockPidSpan], buf[storeLockPidSpan:]
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(head)))
	if err != nil || pid <= 0 {
		return 0, ""
	}
	role, _, _ = strings.Cut(string(tail), "\n")
	return pid, strings.TrimSpace(role)
}

func StoreLockOwner() (pid int, held bool) {
	h := StoreLockHeldAt(StoreLockPath())
	return h.recorded, h.Held
}

func StoreLockHolder() (who string, pid int, held bool) {
	h := StoreLockHeldAt(StoreLockPath())
	return h.Who, h.Pid, h.Held
}

type StoreLockHolding struct {
	Held     bool
	Pid      int
	Role     string
	Who      string
	recorded int
}

func (h StoreLockHolding) Angelus() bool {
	return h.Held && h.Pid > 0 && (h.Role == StoreLockAngelus || h.Role == "")
}

func StoreLockHeldAt(path string) StoreLockHolding {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return StoreLockHolding{}
	}
	defer f.Close()
	if TryLockFile(f) == nil {
		return StoreLockHolding{}
	}
	return DescribeStoreLockHolder(f)
}

func DescribeStoreLockHolder(f *os.File) StoreLockHolding {
	pid, role := readStoreLockRecord(f)
	h := StoreLockHolding{Held: true, recorded: pid}
	switch {
	case pid <= 0:
		h.Who = "a process that recorded no pid"
		return h
	case processGone(pid):
		h.Who = fmt.Sprintf("a process other than the one on record (pid %d, which is gone)", pid)
		return h
	case recordedBefore(f, pid):
		h.Who = fmt.Sprintf("a process other than the one on record (pid %d, which started after the record)", pid)
		return h
	}
	h.Pid, h.Role = pid, role
	if cmd := processCommand(pid); cmd != "" {
		h.Who = fmt.Sprintf("pid %d (%s)", pid, cmd)
	} else if role != "" {
		h.Who = fmt.Sprintf("pid %d (%s)", pid, role)
	} else {
		h.Who = fmt.Sprintf("pid %d", pid)
	}
	return h
}

func recordedBefore(f *os.File, pid int) bool {
	st, err := f.Stat()
	return err == nil && processStartedAfter(pid, st.ModTime())
}

func OpenStoreLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store lock: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store lock: %w", err)
	}
	return f, nil
}

func TryStoreLock(f *os.File, role string) bool {
	if TryLockFile(f) != nil {
		return false
	}
	RecordStoreLockOwner(f, role)
	return true
}

type StoreHeldError struct {
	Path    string
	Holding StoreLockHolding
}

func (e *StoreHeldError) Error() string {
	if e.Holding.Angelus() {
		return fmt.Sprintf("the store is held by an angelus, %s; stop it first (figaro stop)", e.Holding.Who)
	}
	return fmt.Sprintf("the store is held by %s; try again once it lets go of %s", e.Holding.Who, e.Path)
}

var ErrStoreHeld = errors.New("store held")

func (e *StoreHeldError) Is(target error) bool { return target == ErrStoreHeld }

func ClaimStore(root, role string) (*os.File, error) {
	path := StoreLockPathOf(root)
	f, err := OpenStoreLock(path)
	if err != nil {
		return nil, err
	}
	if TryStoreLock(f, role) {
		return f, nil
	}
	h := DescribeStoreLockHolder(f)
	f.Close()
	return nil, &StoreHeldError{Path: path, Holding: h}
}

const maintenanceStops = 5

func HoldStoreForMaintenance(ctx context.Context, root, role string, notice io.Writer) (*os.File, error) {
	path := StoreLockPathOf(root)
	f, err := OpenStoreLock(path)
	if err != nil {
		return nil, err
	}
	if TryStoreLock(f, role) {
		return f, nil
	}
	probe, err := os.Open(path)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("store lock: %w", err)
	}
	defer probe.Close()
	got := make(chan error, 1)
	go func() { got <- LockFileBlocking(f) }()
	abandon := func() {
		go func() {
			<-got
			f.Close()
		}()
	}
	stopped := map[int]bool{}
	waitedOn := ""
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-got:
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("store lock: %w", err)
			}
			RecordStoreLockOwner(f, role)
			return f, nil
		case <-ctx.Done():
			abandon()
			return nil, ctx.Err()
		case <-tick.C:
		}
		h := DescribeStoreLockHolder(probe)
		switch {
		case h.Angelus() && !stopped[h.Pid]:
			if len(stopped) == maintenanceStops {
				abandon()
				return nil, fmt.Errorf("stopped %d angelus starts and another took the store each time (now %s); something restarts it as fast as it stops", len(stopped), h.Who)
			}
			if err := StopProcess(h.Pid); err != nil {
				abandon()
				return nil, fmt.Errorf("stop the angelus that holds the store (%s): %w", h.Who, err)
			}
			stopped[h.Pid] = true
			fmt.Fprintf(notice, "stopping the angelus that holds the store, %s; waiting for it to let go\n", h.Who)
		case !h.Angelus() && h.Who != waitedOn:
			waitedOn = h.Who
			fmt.Fprintf(notice, "the store is held by %s; waiting for it to let go\n", h.Who)
		}
	}
}
