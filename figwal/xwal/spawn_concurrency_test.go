package xwal

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type heldBirth struct {
	reached chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func holdFirstBirthAt(f *Trunks, step string) *heldBirth {
	h := &heldBirth{reached: make(chan struct{}), gate: make(chan struct{})}
	f.testBirthStep = func(s string) {
		if s != step {
			return
		}
		held := false
		h.once.Do(func() { held = true })
		if held {
			close(h.reached)
			<-h.gate
		}
	}
	return h
}

func (h *heldBirth) wait(t *testing.T) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the birth never reached the held step")
	}
}

func (h *heldBirth) release() {
	select {
	case <-h.gate:
	default:
		close(h.gate)
	}
}

func TestASpawnDoesNotWaitOnAnotherSpawn(t *testing.T) {
	f, first := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	second, err := f.SpawnUnderStump("s")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Append(second, 0, []byte(`"m"`), nil); err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(f, "settled")
	defer held.release()
	heldDone := make(chan error, 1)
	go func() { _, err := f.ForkTail(first); heldDone <- err }()
	held.wait(t)
	done := make(chan error, 3)
	go func() { _, err := f.ForkTail(second); done <- err }()
	go func() { _, err := f.ForkAt(second, 1); done <- err }()
	go func() { _, err := f.SpawnUnderStump("s"); done <- err }()
	for range 3 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a spawn waited for another spawn to finish")
		}
	}
	held.release()
	if err := <-heldDone; err != nil {
		t.Fatal(err)
	}
}

func TestAForkDoesNotWaitOnItsParentsAppendsNorTheyOnIt(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	if _, _, err := f.Append(trunk, 0, []byte(`"m"`), nil); err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(f, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(trunk); forked <- err }()
	held.wait(t)
	appended := make(chan error, 1)
	go func() {
		for range 20 {
			if _, _, err := f.Append(trunk, 0, []byte(`"x"`), nil); err != nil {
				appended <- err
				return
			}
		}
		appended <- nil
	}()
	select {
	case err := <-appended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the parent's appends waited for its fork")
	}
	held.release()
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

func TestARemovalDoesNotWaitForABirthAndTheLateBirthIsDiscarded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, _ := seedTrunk(t, dir)
	victim, err := f.SpawnUnderStump("s")
	if err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(f, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(victim); forked <- err }()
	held.wait(t)
	removed := make(chan error, 1)
	go func() { removed <- f.Remove(victim, false) }()
	select {
	case err := <-removed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the removal waited for the birth in progress")
	}
	held.release()
	select {
	case err := <-forked:
		if !errors.Is(err, ErrUnknownTrunk) {
			t.Fatalf("fork of a removed parent = %v, want ErrUnknownTrunk", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the late birth never returned")
	}
	if f.hasHead(victim) {
		t.Fatal("the removed trunk still has a head")
	}
	for _, n := range f.idx.All() {
		if n.From != "" && f.node(n.From) == nil {
			t.Fatalf("node with a missing parent %q is listed", n.From)
		}
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "main"))
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "main", e.Name(), nodeMarkerName)); err != nil {
			t.Fatalf("an unpublished birth left %s behind", e.Name())
		}
	}
}

func TestARetainPinsTheBaseOfABirthInFlight(t *testing.T) {
	fx := newRetainFixture(t)
	fx.patch(10)
	at := fx.last(fx.form)
	want, err := fx.stateOf(fx.form, at)
	if err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(fx.f, "settled")
	defer held.release()
	born := make(chan TrunkID, 1)
	go func() {
		child, err := fx.f.SpawnChildKind(fx.form, "conversation")
		if err != nil {
			t.Error(err)
		}
		born <- child
	}()
	held.wait(t)
	fx.patch(30)
	retained := make(chan error, 1)
	go func() {
		_, err := fx.f.Retain(fx.formNode(), "chalkboard", false)
		retained <- err
	}()
	select {
	case err := <-retained:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retain waited for the birth in progress")
	}
	held.release()
	child := <-born
	fx.pins[child], fx.state[child] = at, want
	fx.childrenRead("after a retain beside the birth")
}

func TestAQuarantineReleaseRefusesWhileAForkOfItsFigaroIsBorn(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	held := holdFirstBirthAt(f, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(trunk); forked <- err }()
	held.wait(t)
	_, err := f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
	if !errors.Is(err, ErrBirthInFlight) {
		t.Fatalf("release beside a birth = %v, want ErrBirthInFlight", err)
	}
	held.release()
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
	_, err = f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
	if !errors.Is(err, ErrNotQuarantined) {
		t.Fatalf("release = %v, want ErrNotQuarantined", err)
	}
}

func TestABirthWhoseReadWasTakenBackIsRetriedNotPublished(t *testing.T) {
	dir := t.TempDir()
	s := openBatchStore(t, dir)
	defer s.Close()
	tr := seedBatchTrunk(t, s, 12)
	reads := 0
	s.Trunks.testBirthStep = func(step string) {
		if step != "read" {
			return
		}
		reads++
		if reads == 1 {
			_ = s.Trunks.DiscardFrom(tr, batchChannel, 12)
		}
	}
	defer func() { s.Trunks.testBirthStep = nil }()
	if _, err := s.Fork(tr, 0); err != nil {
		t.Fatal(err)
	}
	if reads != 2 {
		t.Fatalf("the birth read its bases %d time(s); a take-back after the first read must send it back to read again", reads)
	}
}
