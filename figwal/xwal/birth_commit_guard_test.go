package xwal

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/figwal/disk"
)

func tickedStore(t *testing.T, dir string) *Store {
	t.Helper()
	opts := testStoreOptions()
	opts.IdleUnload = -1
	s, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func writeRecords(t *testing.T, s *Store, trunk string) {
	t.Helper()
	lt, err := s.Append(trunk, "ir", 0, []byte(`{"birth":true}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	patch, _ := MapSetPatch([]string{"k"}, []byte(`"v"`))
	clt, err := s.Append(trunk, "chalkboard", 0, patch, nil)
	if err != nil {
		t.Fatal(err)
	}
	for ch, at := range map[string]uint64{"ir": lt, "chalkboard": clt} {
		if err := s.WriteChannelThrough(trunk, ch, at); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncChannelThrough(trunk, ch, at); err != nil {
			t.Fatal(err)
		}
	}
}

func markerIn(s *Store, trunk string) string {
	return filepath.Join(s.irDir(s.head(trunk)), nodeMarkerName)
}

func present(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isMarkerTemp(p string) bool {
	return strings.HasPrefix(filepath.Base(p), "."+nodeMarkerName+"-")
}

type fileSyncs struct {
	mu    sync.Mutex
	paths []string
}

func (f *fileSyncs) add(p string) error {
	f.mu.Lock()
	f.paths = append(f.paths, p)
	f.mu.Unlock()
	return nil
}

func (f *fileSyncs) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

type dirSync struct {
	dir    string
	marker bool
}

func TestABirthSyncsEachOfItsDirectoriesOnceAfterItsMarkerAndHoldsBackNoOtherNode(t *testing.T) {
	dir := t.TempDir()
	s := tickedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	sibling, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	marker := markerIn(s, child)
	var mu sync.Mutex
	var seen []dirSync
	stop := disk.ObserveDirSyncs(func(d string) {
		mu.Lock()
		seen = append(seen, dirSync{filepath.Clean(d), present(marker)})
		mu.Unlock()
	})
	defer stop()
	writeRecords(t, s, child)
	writeRecords(t, s, sibling)
	if err := s.SyncBirthMarker(child); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	stop()
	mu.Lock()
	seen = slices.Clone(seen)
	mu.Unlock()
	key := s.head(child)
	for _, ch := range []string{"ir", "chalkboard"} {
		want := filepath.Clean(s.channelDir(ch, key))
		var n int
		for _, e := range seen {
			if e.dir != want {
				continue
			}
			n++
			if !e.marker {
				t.Fatalf("%s was synced before the child's marker was in place", want)
			}
		}
		if n != 1 {
			t.Fatalf("%s was synced %d times during the birth, want once at its commit", want, n)
		}
	}
	sib := filepath.Clean(s.channelDir("chalkboard", s.head(sibling)))
	if !slices.ContainsFunc(seen, func(e dirSync) bool { return e.dir == sib }) {
		t.Fatalf("a birth in flight held back the directory sync of another node's new segment (%s)", sib)
	}
}

func TestACommitSyncsTheMarkerItWasNotGivenSynced(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	var synced fileSyncs
	s.Trunks.testSyncFile = synced.add
	checked := false
	s.Trunks.testBirthStep = func(step string) {
		if step == "commit" {
			checked = true
			if !slices.ContainsFunc(synced.list(), isMarkerTemp) {
				t.Errorf("the marker is renamed into place with no data fsync behind it (synced %v)", synced.list())
			}
		}
	}
	defer func() { s.Trunks.testSyncFile, s.Trunks.testBirthStep = nil, nil }()
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("the commit never reached its rename")
	}
}

func TestSyncBirthMarkerLeavesTheCommitOnlyItsRenameAndDirectories(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	var synced fileSyncs
	var committing atomic.Bool
	s.Trunks.testSyncFile = func(p string) error {
		if committing.Load() && isMarkerTemp(p) {
			t.Errorf("the commit synced %s again; SyncBirthMarker had made it durable", p)
		}
		return synced.add(p)
	}
	defer func() { s.Trunks.testSyncFile = nil }()
	if err := s.SyncBirthMarker(child); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(synced.list(), isMarkerTemp) {
		t.Fatalf("SyncBirthMarker synced %v, not the marker", synced.list())
	}
	committing.Store(true)
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
}

func TestACommitThatFailsIsRetriedWholeBeforeOrAfterItsRename(t *testing.T) {
	for _, at := range []string{"marker", "directory"} {
		t.Run(at, func(t *testing.T) {
			s := tickedStore(t, t.TempDir())
			defer s.Close()
			a := seededParent(t, s)
			child, err := s.ForkTail(a, CommitWithFirstSegment())
			if err != nil {
				t.Fatal(err)
			}
			writeRecords(t, s, child)
			var failed atomic.Bool
			fail := func() error {
				if failed.Swap(true) {
					return nil
				}
				return errors.New("injected I/O error")
			}
			var mu sync.Mutex
			var dirs []string
			if at == "marker" {
				s.Trunks.testSyncFile = func(string) error { return fail() }
			} else {
				s.Trunks.testNodeDirErr = func(string) error { return fail() }
			}
			s.Trunks.testSyncNodeDir = func(d string) {
				mu.Lock()
				dirs = append(dirs, d)
				mu.Unlock()
			}
			count := func() int {
				mu.Lock()
				defer mu.Unlock()
				return len(dirs)
			}
			defer func() {
				s.Trunks.testSyncFile, s.Trunks.testNodeDirErr, s.Trunks.testSyncNodeDir = nil, nil, nil
			}()
			if err := s.CommitBirth(child); err == nil {
				t.Fatal("a commit whose fsync failed reported success")
			}
			before := count()
			if err := s.CommitBirth(child); err != nil {
				t.Fatal(err)
			}
			if !present(markerIn(s, child)) {
				t.Fatal("the retried commit left the marker out of place")
			}
			if count() == before {
				t.Fatal("the retried commit returned without syncing the child's directories")
			}
		})
	}
}

func TestTheBackgroundTickLeavesABirthInFlightToItsOwner(t *testing.T) {
	dir := t.TempDir()
	s := tickedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	for range 5 {
		s.Kick()
		time.Sleep(25 * time.Millisecond)
	}
	if present(markerIn(s, child)) {
		t.Fatal("the background tick committed a birth its owner had not committed")
	}
	crashed := copyStoreDir(t, dir)
	r, err := OpenStore(crashed, testStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	_, listed := r.Trunks.InfoLight(child)
	r.Close()
	if listed {
		t.Fatal("a birth its owner had not committed is listed in a crash copy")
	}
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	if !present(markerIn(s, child)) {
		t.Fatal("the owner's commit left the marker out of place")
	}
}

func TestACommitWaitsForAnotherCommitOfTheSameBirthToFinish(t *testing.T) {
	saved := abandonedBirth
	abandonedBirth = time.Nanosecond
	defer func() { abandonedBirth = saved }()
	s := tickedStore(t, t.TempDir())
	a := seededParent(t, s)
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var once sync.Once
	var armed sync.Mutex
	hold := false
	s.Trunks.testSyncNodeDir = func(string) {
		armed.Lock()
		h := hold
		armed.Unlock()
		if !h {
			return
		}
		once.Do(func() {
			entered <- struct{}{}
			<-release
		})
	}
	armed.Lock()
	hold = true
	armed.Unlock()
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the tick never took up the abandoned birth")
	}
	done := make(chan error, 1)
	go func() { done <- s.CommitBirth(child) }()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("CommitBirth returned %v while another commit of the same birth was still in its directory fsync", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !present(markerIn(s, child)) {
		t.Fatal("the marker is not in place after both commits returned")
	}
	s.Close()
}

func TestARemovedChildLeavesNoBirthPending(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	key := s.head(child)
	if err := s.Remove(child, false); err != nil {
		t.Fatal(err)
	}
	if left := s.commits.keys(0); slices.Contains(left, key) {
		t.Fatalf("the removed child %s still has a birth pending", key)
	}
	if s.commits.defers(s.channelDir("ir", key)) {
		t.Fatal("a removed child still defers its directory syncs")
	}
}

func TestOnlyTheDirectoriesOfABirthInFlightDeferTheirSyncs(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	sibling, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"ir", "chalkboard"} {
		if !s.commits.defers(s.channelDir(ch, s.head(child))) {
			t.Fatalf("the birth in flight does not defer its %s directory", ch)
		}
		for _, other := range []string{a, sibling} {
			if s.commits.defers(s.channelDir(ch, s.head(other))) {
				t.Fatalf("a birth in flight defers the %s directory of %s, which is not being born", ch, other)
			}
		}
	}
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	if s.commits.defers(s.channelDir("ir", s.head(child))) {
		t.Fatal("a committed birth still defers its directory syncs")
	}
}

func TestACommitterWaitingOnAFailedCommitGetsItsError(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.Trunks.testSyncFile = func(string) error {
		first := false
		once.Do(func() { first = true })
		if !first {
			return nil
		}
		close(entered)
		<-release
		return errors.New("injected I/O error")
	}
	defer func() { s.Trunks.testSyncFile = nil }()
	owner := make(chan error, 1)
	go func() { owner <- s.CommitBirth(child) }()
	<-entered
	waiter := make(chan error, 1)
	go func() { waiter <- s.CommitBirth(child) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-owner; err == nil {
		t.Fatal("the commit whose marker fsync failed reported success")
	}
	if err := <-waiter; err == nil {
		t.Fatal("a committer waiting on a failed commit acknowledged the birth as durable")
	}
}

func TestABirthsForkMarkersAreSyncedWithItsNodeMarker(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	var synced fileSyncs
	s.Trunks.testSyncFile = synced.add
	defer func() { s.Trunks.testSyncFile = nil }()
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	key := s.head(child)
	for _, ch := range []string{"ir", "chalkboard"} {
		fork := filepath.Join(s.channelDir(ch, key), ".fork")
		if !slices.Contains(synced.list(), fork) {
			t.Fatalf("the birth committed without syncing its %s fork marker (synced %v)", ch, synced.list())
		}
	}
}

func reservedBirths(s *Store) []string {
	s.commits.mu.Lock()
	defer s.commits.mu.Unlock()
	var out []string
	for k := range s.commits.nodes {
		out = append(out, k)
	}
	return out
}

func TestABirthIsReservedFromItsMintSoTheTickLeavesItsFilesAlone(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	held := holdFirstBirthAt(s.Trunks, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := s.ForkTail(a, CommitWithFirstSegment()); forked <- err }()
	held.wait(t)
	reserved := reservedBirths(s)
	if len(reserved) != 1 {
		t.Fatalf("a birth whose marker is not yet written is not reserved (pending %v)", reserved)
	}
	child := reserved[0]
	if err := s.Trunks.syncForkCaches(); err != nil {
		t.Fatal(err)
	}
	if len(s.forkCaches.peek(child)) == 0 {
		t.Fatal("the tick's fork-marker flush took a birth's files before its marker was written")
	}
	held.release()
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

func TestABirthThatFailsLeavesNothingPending(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	held := holdFirstBirthAt(s.Trunks, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := s.ForkTail(a, CommitWithFirstSegment()); forked <- err }()
	held.wait(t)
	if err := s.Remove(a, false); err != nil {
		t.Fatal(err)
	}
	held.release()
	if err := <-forked; err == nil {
		t.Fatal("a fork of a removed parent was published")
	}
	if left := reservedBirths(s); len(left) != 0 {
		t.Fatalf("a birth that was never published left %v pending", left)
	}
}

func TestACommitSyncsTheChannelRootsThatGainedTheNode(t *testing.T) {
	s := tickedStore(t, t.TempDir())
	defer s.Close()
	a := seededParent(t, s)
	child, err := s.ForkTail(a, CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	marker := markerIn(s, child)
	var mu sync.Mutex
	var seen []dirSync
	stop := disk.ObserveDirSyncs(func(d string) {
		mu.Lock()
		seen = append(seen, dirSync{filepath.Clean(d), present(marker)})
		mu.Unlock()
	})
	defer stop()
	if err := s.CommitBirth(child); err != nil {
		t.Fatal(err)
	}
	stop()
	mu.Lock()
	seen = slices.Clone(seen)
	mu.Unlock()
	for _, ch := range []string{"ir", "chalkboard"} {
		root := filepath.Clean(filepath.Dir(s.channelDir(ch, s.head(child))))
		if !slices.ContainsFunc(seen, func(e dirSync) bool { return e.dir == root && e.marker }) {
			t.Fatalf("the commit did not sync the channel root %s, which gained the child's directory", root)
		}
	}
}
