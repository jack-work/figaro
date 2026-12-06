package xwal

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jack-work/figaro/figwal/disk"
)

// durableDentries models what a crash keeps of a directory: the entries it
// had at its last fsync, or at the start of the test if it was never synced
// since. A directory that did not exist at the start and was never synced
// keeps nothing. File contents are copied whole.
type durableDentries struct {
	mu    sync.Mutex
	root  string
	names map[string]map[string]bool
}

func watchDurableDentries(t *testing.T, root string) *durableDentries {
	t.Helper()
	d := &durableDentries{root: filepath.Clean(root), names: map[string]map[string]bool{}}
	if err := filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			d.record(p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stop := disk.ObserveDirSyncs(d.record)
	t.Cleanup(stop)
	return d
}

func (d *durableDentries) record(dir string) {
	dir = filepath.Clean(dir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	set := make(map[string]bool, len(ents))
	for _, e := range ents {
		set[e.Name()] = true
	}
	d.mu.Lock()
	d.names[dir] = set
	d.mu.Unlock()
}

func (d *durableDentries) crashCopy(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "crash")
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.copyDir(d.root, dst); err != nil {
		t.Fatalf("copying the store as a crash would leave it: %v", err)
	}
	return dst
}

func (d *durableDentries) copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	kept := d.names[filepath.Clean(src)]
	for _, e := range ents {
		if !kept[e.Name()] {
			continue
		}
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := d.copyDir(from, to); err != nil {
				return err
			}
			continue
		}
		if err := copyFileWhole(from, to); err != nil {
			return err
		}
	}
	return nil
}

func copyFileWhole(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func bornAndCommitted(t *testing.T, s *Store, parent string) string {
	t.Helper()
	child, err := s.ForkTail(parent, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	lt, err := s.Append(child, "ir", 0, []byte(`{"birth":true}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteChannelThrough(child, "ir", lt); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncChannelThrough(child, "ir", lt); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	return child
}

func TestACrashThatDropsUnsyncedEntriesKeepsAForkWhoseCommitReturned(t *testing.T) {
	dir := t.TempDir()
	s := tickedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	want := parentRecords(t, s, a)
	durable := watchDurableDentries(t, dir)
	child := bornAndCommitted(t, s, a)
	crashed := durable.crashCopy(t)
	probeCrashCopy(t, crashed, want, child)
	reopened, err := OpenStore(crashed, testStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	_, payload, err := reopened.Read(child, "ir", mainTailOf(t, reopened, child))
	if err != nil || string(payload) != `{"birth":true}` {
		t.Fatalf("after a crash that kept only synced entries the child's first record reads %s (err %v)", payload, err)
	}
}

func TestACrashThatDropsUnsyncedEntriesAtEveryBirthStepLeavesAWholeStore(t *testing.T) {
	for _, step := range []string{"registered", "read", "written", "validated", "marker", "published", "commit", "committed"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			s := tickedStore(t, dir)
			defer s.Close()
			a := seededParent(t, s)
			want := parentRecords(t, s, a)
			durable := watchDurableDentries(t, dir)
			var crashed string
			s.Trunks.testBirthStep = func(at string) {
				if at == step && crashed == "" {
					crashed = durable.crashCopy(t)
				}
			}
			child := bornAndCommitted(t, s, a)
			s.Trunks.testBirthStep = nil
			if crashed == "" {
				t.Fatalf("the birth never reached %q", step)
			}
			if step == "committed" {
				probeCrashCopy(t, crashed, want, child)
			} else {
				probeCrashCopy(t, crashed, want)
			}
		})
	}
}

func TestACrashThatDropsUnsyncedEntriesAfterAForkBesideAnAppendInFlight(t *testing.T) {
	dir := t.TempDir()
	s := tickedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	durableNow(t, s)
	want := parentRecords(t, s, a)
	durable := watchDurableDentries(t, dir)

	entered, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	s.Trunks.testAfterReadLock = func() {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	appended := make(chan error, 1)
	go func() {
		_, err := s.Append(a, "ir", 0, []byte(`{"in flight":true}`), nil)
		appended <- err
	}()
	<-entered
	child := bornAndCommitted(t, s, a)
	crashed := durable.crashCopy(t)
	close(release)
	if err := <-appended; err != nil {
		t.Fatal(err)
	}
	s.Trunks.testAfterReadLock = nil
	probeCrashCopy(t, crashed, want, child)
	reopened, err := OpenStore(crashed, testStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	info, ok := reopened.Trunks.InfoLight(child)
	if !ok {
		t.Fatal("the fork is not listed after the crash")
	}
	if info.BranchedLT != uint64(len(want))+1 {
		t.Fatalf("the fork's base is %d after the crash, want %d: one past the parent's durable records", info.BranchedLT, len(want)+1)
	}
}
