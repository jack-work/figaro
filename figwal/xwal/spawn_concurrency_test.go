package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	held := holdFirstBirthAt(f, "written")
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
	held := holdFirstBirthAt(f, "written")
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
	limit := birthDrainLimit
	birthDrainLimit = time.Minute
	t.Cleanup(func() { birthDrainLimit = limit })
	dir := filepath.Join(t.TempDir(), "f")
	f, _ := seedTrunk(t, dir)
	victim, err := f.SpawnUnderStump("s")
	if err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(f, "written")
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
	held := holdFirstBirthAt(fx.f, "written")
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
	type retention struct {
		r   Retention
		err error
	}
	retained := make(chan retention, 1)
	go func() {
		r, err := fx.f.Retain(fx.formNode(), "chalkboard", false)
		retained <- retention{r, err}
	}()
	select {
	case got := <-retained:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if !slices.Contains(got.r.Pins, at) {
			t.Fatalf("the retain pinned %v, not the base %d of the birth in flight", got.r.Pins, at+1)
		}
		if len(got.r.Dropped) == 0 {
			t.Fatal("a birth with named bases kept the whole node: its pin should keep only its own segment")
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
	held := holdFirstBirthAt(f, "written")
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

func TestABirthTakesNoCutGate(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	f.cutMu.Lock()
	defer f.cutMu.Unlock()
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(trunk); forked <- err }()
	select {
	case err := <-forked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a birth waited on the cut gate")
	}
}

func TestARetainWhileABirthReadsItsBasesDropsNothing(t *testing.T) {
	fx := newRetainFixture(t)
	fx.patch(10)
	held := holdFirstBirthAt(fx.f, "registered")
	defer held.release()
	born := make(chan error, 1)
	go func() {
		_, err := fx.f.SpawnChildKind(fx.form, "conversation")
		born <- err
	}()
	held.wait(t)
	fx.patch(30)
	r, err := fx.f.Retain(fx.formNode(), "chalkboard", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Dropped) != 0 {
		t.Fatalf("a retain dropped %v while a birth on the node had not yet named its bases", r.Dropped)
	}
	held.release()
	if err := <-born; err != nil {
		t.Fatal(err)
	}
	if again, _ := fx.f.Retain(fx.formNode(), "chalkboard", true); len(again.Dropped) == 0 {
		t.Fatal("the fixture has nothing to drop once the birth is done; the test proves nothing")
	}
}

func TestABirthWaitsOnlyForACutOfItsOwnParentAlreadyRunning(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	parent, ok := f.idx.Head(string(trunk))
	if !ok {
		t.Fatal("no head")
	}
	endCut := f.beginSegmentCut(parent)
	other := make(chan error, 1)
	go func() { _, err := f.SpawnUnderRoot(); other <- err }()
	select {
	case err := <-other:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		endCut()
		t.Fatal("a birth under another node waited for the cut")
	}
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(trunk); forked <- err }()
	select {
	case err := <-forked:
		endCut()
		t.Fatalf("a fork read its parent while a cut of it was running (err %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	endCut()
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

func holdCut(f *Trunks) (reached, gate chan struct{}) {
	reached, gate = make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.testCutStep = func() {
		once.Do(func() {
			close(reached)
			<-gate
		})
	}
	return reached, gate
}

func forkWaitsForTheHeldCut(t *testing.T, fork func() error, reached, gate chan struct{}) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the cut never reached its step")
	}
	forked := make(chan error, 1)
	go func() { forked <- fork() }()
	select {
	case err := <-forked:
		close(gate)
		t.Fatalf("a birth read its parent while the parent was being cut (err %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(gate)
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

func TestABirthWaitsForARetainOfItsParentInProgress(t *testing.T) {
	fx := newRetainFixture(t)
	fx.patch(40)
	reached, gate := holdCut(fx.f)
	retained := make(chan error, 1)
	go func() {
		_, err := fx.f.Retain(fx.formNode(), "chalkboard", false)
		retained <- err
	}()
	forkWaitsForTheHeldCut(t, func() error {
		_, err := fx.f.SpawnChildKind(fx.form, "conversation")
		return err
	}, reached, gate)
	if err := <-retained; err != nil {
		t.Fatal(err)
	}
}

func TestABirthWaitsForAQuarantineReleaseOfItsLineageInProgress(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	reached, gate := holdCut(f)
	released := make(chan error, 1)
	go func() {
		_, err := f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
		released <- err
	}()
	forkWaitsForTheHeldCut(t, func() error {
		_, err := f.ForkTail(trunk)
		return err
	}, reached, gate)
	if err := <-released; !errors.Is(err, ErrNotQuarantined) {
		t.Fatalf("release = %v, want ErrNotQuarantined", err)
	}
}

func markedWhenInspected(f *Trunks, node string) func() bool {
	state := rootTopologyStateFor(f.registryRoot)
	var mu sync.Mutex
	inspected, marked := false, true
	f.testInspectBirths = func() {
		state.mu.Lock()
		cut := state.cutsInFlight[node] > 0
		state.mu.Unlock()
		mu.Lock()
		inspected = true
		marked = marked && cut
		mu.Unlock()
	}
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		return inspected && marked
	}
}

func TestARetainMarksItsNodeBeforeItReadsTheBirthsOnIt(t *testing.T) {
	fx := newRetainFixture(t)
	fx.patch(40)
	ok := markedWhenInspected(fx.f, fx.formNode())
	if _, err := fx.f.Retain(fx.formNode(), "chalkboard", false); err != nil {
		t.Fatal(err)
	}
	if !ok() {
		t.Fatal("the retain read the births on its node before marking its cut: a birth could register unseen in between")
	}
}

func TestAQuarantineReleaseMarksItsLineageBeforeItDrainsBirths(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	leaf, _ := f.idx.Head(string(trunk))
	ok := markedWhenInspected(f, leaf)
	_, err := f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
	if !errors.Is(err, ErrNotQuarantined) {
		t.Fatalf("release = %v, want ErrNotQuarantined", err)
	}
	if !ok() {
		t.Fatal("the release drained births before marking its lineage: a birth could register unseen in between")
	}
}

func TestAQuarantineReleaseMarksItsLineageBeforeItReadsTheIndex(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	leaf, _ := f.idx.Head(string(trunk))
	state := rootTopologyStateFor(f.registryRoot)
	read, marked := false, true
	f.testReadIndex = func() {
		state.mu.Lock()
		cut := state.cutsInFlight[leaf] > 0
		state.mu.Unlock()
		read, marked = true, marked && cut
	}
	_, err := f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
	f.testReadIndex = nil
	if !errors.Is(err, ErrNotQuarantined) {
		t.Fatalf("release = %v, want ErrNotQuarantined", err)
	}
	if !read || !marked {
		t.Fatal("the release read which figaros share its segments before marking its lineage: a birth could add one unseen")
	}
}

// The drain must come before the scan: a birth registered before the mark
// publishes during the drain, and only a scan after it sees the child as a
// sharer of the segment being cut.
func TestAQuarantineReleaseDrainsBirthsBeforeItReadsTheIndex(t *testing.T) {
	f, trunk := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	var order []string
	f.testInspectBirths = func() { order = append(order, "drain") }
	f.testReadIndex = func() { order = append(order, "scan") }
	_, err := f.ReleaseQuarantine(trunk, "", 0, t.TempDir(), true)
	f.testInspectBirths, f.testReadIndex = nil, nil
	if !errors.Is(err, ErrNotQuarantined) {
		t.Fatalf("release = %v, want ErrNotQuarantined", err)
	}
	if fmt.Sprint(order) != "[drain scan]" {
		t.Fatalf("the release ran %v; a birth that publishes during the drain is a sharer only a later scan sees", order)
	}
}
