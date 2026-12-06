package xwal

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// A birth that validated before its parent was marked dead publishes under
// the index lock it validated under. The removal must not make its plan
// durable before that publish lands, or a crash leaves the child listed
// without the parent it reads its prefix from.
func TestACrashAfterARemovalPlanNeverLeavesALateBirthWithoutItsPrefix(t *testing.T) {
	dir := t.TempDir()
	s := forkCacheStore(t, dir)
	defer s.Close()
	p, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		lt, err := s.Append(p, "main", 0, fmt.Appendf(nil, `"p%d"`, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(p, "aux", lt, []byte(`"pa"`), nil); err != nil {
			t.Fatal(err)
		}
	}
	durableNow(t, s)

	validated, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.Trunks.testBirthStep = func(step string) {
		if step == "validated" {
			once.Do(func() {
				close(validated)
				<-release
			})
		}
	}
	planDurable, birthDone := make(chan struct{}), make(chan struct{})
	var image string
	var planOnce sync.Once
	s.Trunks.testRemovalStep = func(step string) {
		if step == "sync-root" {
			planOnce.Do(func() {
				close(planDurable)
				<-birthDone
				image = copyStoreDir(t, dir)
			})
		}
	}
	type birth struct {
		child string
		err   error
	}
	var b birth
	go func() {
		b.child, b.err = s.Trunks.ForkTail(p)
		close(birthDone)
	}()
	<-validated
	removed := make(chan error, 1)
	go func() { removed <- s.Remove(p, true) }()
	select {
	case <-planDurable:
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-birthDone
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	s.Trunks.testBirthStep, s.Trunks.testRemovalStep = nil, nil
	if image == "" {
		t.Fatal("the removal never made its plan durable")
	}
	if b.err != nil {
		t.Logf("the late birth failed: %v", b.err)
		return
	}
	c := forkCacheStore(t, image)
	defer c.Close()
	if _, ok := c.HeadNode(b.child); !ok {
		return
	}
	rs, err := c.RecordsFrom(b.child, "main", 0, 0)
	if err != nil || len(rs) < 3 {
		t.Fatalf("after a crash at the removal's durable plan the late child %s reads %d records (err %v), not its 3-record prefix", b.child, len(rs), err)
	}
}

// A birth that has not validated when its parent is marked dead must not
// publish, even while the parent is still indexed: the removal's plan is
// already durable without it. The birth is released at the plan's
// directory sync, before the removal takes the index lock, and the removal
// waits for the birth to finish there, so only the dead mark can stop it.
func TestABirthValidatingAfterItsParentIsMarkedDeadIsDiscarded(t *testing.T) {
	dir := t.TempDir()
	s := forkCacheStore(t, dir)
	defer s.Close()
	p, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(p, "main", 0, []byte(`"p0"`), nil); err != nil {
		t.Fatal(err)
	}
	durableNow(t, s)
	held := holdFirstBirthAt(s.Trunks, "written")
	defer held.release()
	type birth struct {
		child string
		err   error
	}
	born := make(chan birth, 1)
	var b birth
	var planOnce sync.Once
	s.Trunks.testRemovalStep = func(step string) {
		if step == "sync-plan-dir" {
			planOnce.Do(func() {
				held.release()
				b = <-born
			})
		}
	}
	go func() {
		child, err := s.Trunks.ForkTail(p)
		born <- birth{child, err}
	}()
	held.wait(t)
	_ = s.Remove(p, true)
	s.Trunks.testRemovalStep = nil
	if b.child == "" && b.err == nil {
		t.Fatal("the removal never reached its plan's directory sync")
	}
	if b.err == nil {
		t.Fatalf("a birth that validated after its parent was marked dead published %s", b.child)
	}
}
