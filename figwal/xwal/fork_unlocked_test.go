package xwal

import (
	"sync"
	"testing"
	"time"
)

// A fork used to hold its parent's lineage lock through the flush and the
// marker's fsyncs, so the parent's appends waited for the whole birth. It
// holds the lock only while it reads the bases.
func TestAParentAppendsWhileItsForkIsFlushing(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	s.syncDirty()
	if _, err := s.Append(a, "ir", 0, []byte(`{"i":0}`), nil); err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(a)
	flushing := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.Trunks.testHeadSync = func(key string) error {
		if key == node {
			once.Do(func() { close(flushing) })
			<-release
		}
		return nil
	}
	defer func() { s.Trunks.testHeadSync = nil }()

	forked := make(chan error, 1)
	go func() {
		_, err := s.ForkTail(a)
		forked <- err
	}()
	<-flushing
	appended := make(chan error, 1)
	go func() {
		_, err := s.Append(a, "ir", 0, []byte(`{"i":1}`), nil)
		appended <- err
	}()
	select {
	case err := <-appended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-forked
		t.Fatal("the parent's append waited for its fork's flush")
	}
	close(release)
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

// Between the fork's read of the bases and its flush, the parent can still
// drop records it had not synced (a failed write takes them back). The fork
// must not share records the parent no longer has: it reads the bases again.
func TestAForkRereadsItsBasesWhenTheParentDiscardsUnderThem(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Append(a, "ir", 0, []byte(`{"m":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(a, "aux", m, []byte(`{"kept":true}`), nil); err != nil {
		t.Fatal(err)
	}
	s.syncDirty()
	dropped, err := s.Append(a, "aux", m, []byte(`{"dropped":true}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(a)
	var once sync.Once
	var discardErr error
	s.Trunks.testHeadSync = func(key string) error {
		if key == node {
			once.Do(func() { discardErr = s.Trunks.DiscardFrom(a, "aux", dropped) })
		}
		return nil
	}
	defer func() { s.Trunks.testHeadSync = nil }()

	done := make(chan struct{})
	var c string
	go func() {
		defer close(done)
		c, err = s.ForkTail(a)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fork never finished")
	}
	if err != nil {
		t.Fatal(err)
	}
	if discardErr != nil {
		t.Fatalf("the discard under the fork failed: %v", discardErr)
	}
	s.Trunks.testHeadSync = nil
	if _, err := s.Append(a, "aux", m, []byte(`{"after":true}`), nil); err != nil {
		t.Fatal(err)
	}
	s.syncDirty()
	if _, payload, err := s.Read(c, "aux", dropped); err == nil {
		t.Fatalf("the fork reads aux %d as %s: its base left a hole the parent refilled after the fork", dropped, payload)
	}
	if _, payload, err := s.Read(c, "aux", dropped-1); err != nil || string(payload) != `{"kept":true}` {
		t.Fatalf("the fork reads aux %d as %s (err %v), want the record its parent kept", dropped-1, payload, err)
	}
}

// Forks taken while the parent appends main and related records as fast as
// it can: every fork shares only records the parent has, at the same LTs.
func TestForksTakenWhileTheParentAppendsShareOnlyWhatTheParentHas(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	appended := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				appended <- nil
				return
			default:
			}
			m, err := s.Append(a, "ir", 0, []byte(`{"m":true}`), nil)
			if err != nil {
				appended <- err
				return
			}
			if _, err := s.Append(a, "aux", m, []byte(`{"aux":true}`), nil); err != nil {
				appended <- err
				return
			}
			if i%7 == 0 {
				s.syncDirty()
			}
		}
	}()
	var forks []string
	for range 40 {
		c, err := s.ForkTail(a)
		if err != nil {
			close(stop)
			t.Fatal(err)
		}
		forks = append(forks, c)
	}
	close(stop)
	if err := <-appended; err != nil {
		t.Fatal(err)
	}
	s.syncDirty()
	for _, c := range forks {
		info, ok := s.Trunks.InfoLight(c)
		if !ok {
			t.Fatalf("fork %s is not listed", c)
		}
		for lt := uint64(1); lt < info.BranchedLT; lt++ {
			_, want, err := s.Read(a, "ir", lt)
			if err != nil {
				t.Fatalf("parent ir %d: %v", lt, err)
			}
			if _, got, err := s.Read(c, "ir", lt); err != nil || string(got) != string(want) {
				t.Fatalf("fork %s reads ir %d as %s (err %v), the parent has %s", c, lt, got, err, want)
			}
		}
	}
}
