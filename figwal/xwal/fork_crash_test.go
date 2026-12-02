package xwal

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func copyStoreDir(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "copy")
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatalf("copying the store as a crash would leave it: %v", err)
	}
	return dst
}

func parentRecords(t *testing.T, s *Store, trunk string) map[uint64]string {
	t.Helper()
	out := map[uint64]string{}
	for lt := uint64(1); lt <= mainTailOf(t, s, trunk); lt++ {
		_, payload, err := s.Read(trunk, "ir", lt)
		if err != nil {
			t.Fatalf("parent ir %d: %v", lt, err)
		}
		out[lt] = string(payload)
	}
	return out
}

// probeCrashCopy opens a store as a crash left it and checks what recovery
// promises: every listed trunk reads its whole shared prefix (no base past
// what its parent kept), the named forks share exactly the parent's records,
// and no node on disk carries a marker the reopened store does not list.
func probeCrashCopy(t *testing.T, dir string, want map[uint64]string, forks ...string) {
	t.Helper()
	s, err := OpenStore(dir, testStoreOptions())
	if err != nil {
		t.Fatalf("the crashed store does not open: %v", err)
	}
	defer s.Close()
	listed := map[string]TrunkInfo{}
	for _, info := range s.Trunks.ListLight() {
		listed[string(info.ID)] = info
		for lt := uint64(1); lt < info.BranchedLT; lt++ {
			if _, _, err := s.Read(string(info.ID), "ir", lt); err != nil {
				t.Fatalf("after the crash %s cannot read ir %d below its base %d: %v", info.ID, lt, info.BranchedLT, err)
			}
		}
	}
	for _, fork := range forks {
		info, ok := listed[fork]
		if !ok {
			t.Fatalf("after the crash the fork %s is not listed", fork)
		}
		for lt := uint64(1); lt < info.BranchedLT; lt++ {
			_, payload, err := s.Read(fork, "ir", lt)
			if err != nil || string(payload) != want[lt] {
				t.Fatalf("after the crash %s reads ir %d as %s (err %v), its parent had %s", fork, lt, payload, err, want[lt])
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "ir"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, ok := readNodeMarker(filepath.Join(dir, "ir", e.Name()))
		if !ok || m.trunk == "" {
			continue
		}
		if _, ok := listed[m.trunk]; !ok {
			t.Fatalf("after the crash node %s carries a marker for %s, which the store does not list", e.Name(), m.trunk)
		}
	}
}

func seededParent(t *testing.T, s *Store) string {
	t.Helper()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := s.Append(a, "ir", 0, fmt.Appendf(nil, `{"synced":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	s.syncDirty()
	for i := range 3 {
		if _, err := s.Append(a, "ir", 0, fmt.Appendf(nil, `{"buffered":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func TestACrashBetweenAForksMarkerAndItsPublishLeavesAWholeFork(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	want := parentRecords(t, s, a)
	var crashed string
	s.Trunks.testBirthStep = func(step string) {
		if step == "marker" && crashed == "" {
			crashed = copyStoreDir(t, dir)
		}
	}
	defer func() { s.Trunks.testBirthStep = nil }()
	c, err := s.ForkTail(a)
	if err != nil {
		t.Fatal(err)
	}
	if crashed == "" {
		t.Fatal("the birth never reached its marker")
	}
	probeCrashCopy(t, crashed, want, c)
}

func TestACrashAfterAForkIsPublishedAndBeforeItsParentFlushesAgain(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	want := parentRecords(t, s, a)
	c, err := s.ForkTail(a)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := s.Append(a, "ir", 0, fmt.Appendf(nil, `{"after":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	probeCrashCopy(t, copyStoreDir(t, dir), want, c)
}

func TestACrashDuringARemoveOfTheForkedParentLeavesNoOrphan(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	want := parentRecords(t, s, a)
	var crashed string
	removed := make(chan error, 1)
	var once sync.Once
	s.Trunks.testBirthStep = func(step string) {
		if step != "marker" {
			return
		}
		once.Do(func() {
			go func() { removed <- s.Remove(a, true) }()
			crashed = copyStoreDir(t, dir)
		})
	}
	defer func() { s.Trunks.testBirthStep = nil }()
	c, err := s.ForkTail(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatalf("removing the parent after its fork: %v", err)
	}
	probeCrashCopy(t, crashed, want, c)
	probeCrashCopy(t, copyStoreDir(t, dir), nil)
	for _, gone := range []string{a, c} {
		if _, ok := s.Trunks.InfoLight(gone); ok {
			t.Fatalf("%s is still listed after the recursive remove", gone)
		}
	}
}

func TestACrashDuringACutOfTheForkedParentKeepsTheForksState(t *testing.T) {
	fx := newRetainFixture(t)
	fx.patch(20)
	fx.birth()
	fx.patch(20)
	var crashed string
	retained := make(chan error, 1)
	var once sync.Once
	fx.f.testBirthStep = func(step string) {
		if step != "marker" {
			return
		}
		once.Do(func() {
			go func() {
				_, err := fx.f.Retain(fx.formNode(), "chalkboard", false)
				retained <- err
			}()
			crashed = copyStoreDir(t, fx.dir)
		})
	}
	child := fx.birth()
	fx.f.testBirthStep = nil
	if err := <-retained; err != nil {
		t.Fatalf("the cut beside the fork: %v", err)
	}
	fx.childrenRead("after the cut")

	reopened, err := openTrunks(crashed, retainCfg())
	if err != nil {
		t.Fatalf("the crashed store does not open: %v", err)
	}
	defer reopened.Close()
	x, err := reopened.Head(string(child))
	if err != nil {
		t.Fatalf("after the crash the fork %s does not open: %v", child, err)
	}
	defer x.Close()
	got, err := x.StateAt("chalkboard", fx.pins[child])
	if err != nil || string(got) != fx.state[child] {
		t.Fatalf("after the crash the fork reads state %s (err %v), want %s", got, err, fx.state[child])
	}
}
