package formdelta

import (
	"errors"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

var _ MoveTeller = (*store.XwalBackend)(nil)

func movedFixture(t *testing.T) (*store.XwalBackend, string, string) {
	t.Helper()
	be := backend(t)
	src, aria := movedFixtureOn(t, be)
	return be, src, aria
}

func movedFixtureOn(t *testing.T, be *store.XwalBackend) (string, string) {
	t.Helper()
	src, _, err := be.CreateForm("", patchOf(map[string]string{"brief": `"b"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordDelivered(be, aria, log, appendRecord(t, log, message.RoleInput)); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"tail"`})); err != nil {
		t.Fatal(err)
	}
	return src, aria
}

func deathsOf(t *testing.T, be *store.XwalBackend, aria, src string) (deaths int, sawTail bool, to string) {
	t.Helper()
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows.Read() {
		ds, _ := rowAt(t, be, aria, e.FigaroLT)
		if d, ok := ds[src]; ok && d.Event == livedoc.FormDeleted {
			deaths++
			to = string(d.Value)
		}
		if d, ok := ds[src+".k"]; ok && string(d.Value) == `"tail"` {
			sawTail = true
		}
	}
	return deaths, sawTail, to
}

func TestAStudierOfAFormThatMovesIsToldWhereWithNoTailLost(t *testing.T) {
	be, src, aria := movedFixture(t)
	be.SetObservedForms(aria, nil)
	release := be.HoldGoing([]string{src})
	if err := TellMovedAway(be, src, "node-b"); err != nil {
		t.Fatal(err)
	}
	release()
	deaths, sawTail, to := deathsOf(t, be, aria, src)
	if deaths != 1 || to != `"node-b"` {
		t.Fatalf("deaths %d, destination %s", deaths, to)
	}
	if !sawTail {
		t.Fatal("the change made just before the move was never told")
	}
	if slices.Contains(be.StudiersOf(src), aria) {
		t.Fatal("the study outlived the death of its source")
	}
	if err := hierarchytest.Of(be).Remove(src, false); err != nil {
		t.Fatal(err)
	}
	log, _ := be.OpenFigIR(aria)
	if err := RecordDelivered(be, aria, log, appendRecord(t, log, message.RoleOutput)); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := deathsOf(t, be, aria, src); again != 1 {
		t.Fatalf("after the unlink the studier was told the death %d times", again)
	}
}

func TestAMoveCutBetweenTheDeathAndTheUnlinkTellsNobodyTwice(t *testing.T) {
	be, src, aria := movedFixture(t)
	if _, err := be.MarkMovedAway(src, "node-b"); err != nil {
		t.Fatal(err)
	}
	log, _ := be.OpenFigIR(aria)
	undo := be.ObserveForAppend(aria, src)
	e := appendRecord(t, log, message.RoleInput)
	undo()
	if err := RecordDelivered(be, aria, log, e); err != nil {
		t.Fatal(err)
	}
	if err := TellMovedAway(be, src, "node-b"); err != nil {
		t.Fatal(err)
	}
	if deaths, _, _ := deathsOf(t, be, aria, src); deaths != 1 {
		t.Fatalf("a move finished after a cut told the death %d times", deaths)
	}
}

func TestARecordThatEndsAStudySeedsNoCursorForIt(t *testing.T) {
	told := arialog.Entry[message.Message]{LT: 2, StudyVersions: map[string]uint64{"@f": 41, "@g": 7},
		Payload: message.Message{Role: message.RoleInput, Study: &message.StudyMark{FormID: "@f"}}}
	seed := SeedFrom(told)
	if v, ok := seed.Studies["@f"]; ok {
		t.Fatalf("a study that ended seeds the next window at %d: a form that comes back skips its change numbered %d", v, v)
	}
	if seed.Studies["@g"] != 7 {
		t.Fatalf("another study's cursor was lost: %v", seed.Studies)
	}
}

type endFailsOnce struct {
	*store.XwalBackend
	failed bool
}

func (f *endFailsOnce) EndStudy(aria, id string) error {
	if !f.failed {
		f.failed = true
		return errors.New("the study could not be ended")
	}
	return f.XwalBackend.EndStudy(aria, id)
}

// The old home tells, then cannot end the study (a crash, a failed write), so
// the move lets go again later. The second pass ends the study and tells
// nothing twice.
func TestAMoveLetGoAgainAfterItsTellTellsNobodyTwice(t *testing.T) {
	be, src, aria := movedFixture(t)
	release := be.HoldGoing([]string{src})
	if err := TellMovedAway(&endFailsOnce{XwalBackend: be}, src, "node-b"); err == nil {
		t.Fatal("the fixture's EndStudy did not fail")
	}
	if err := TellMovedAway(be, src, "node-b"); err != nil {
		t.Fatal(err)
	}
	release()
	if slices.Contains(be.StudiersOf(src), aria) {
		t.Fatal("the second pass did not end the study")
	}
	log, _ := be.OpenFigIR(aria)
	if err := RecordDelivered(be, aria, log, appendRecord(t, log, message.RoleOutput)); err != nil {
		t.Fatal(err)
	}
	if deaths, _, _ := deathsOf(t, be, aria, src); deaths != 1 {
		t.Fatalf("a move let go twice told the death %d times", deaths)
	}
	told := 0
	for _, e := range log.Read() {
		if m := e.Payload.Study; m != nil && !m.Began && m.FormID == src {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("%d told records for one move", told)
	}
}

type busyResident struct{ asked []string }

func (r *busyResident) TellResident(aria, id string) (bool, error) {
	r.asked = append(r.asked, aria)
	return true, errors.New("still inside its round")
}

// A studier whose agent took the tell is left to it, even when the agent has
// not reached its round boundary yet: a record written for it now could land
// between a tool call and its result.
func TestAStudierWhoseAgentTookTheTellGetsNoRecordFromTheMove(t *testing.T) {
	be, src, aria := movedFixture(t)
	resident := &busyResident{}
	release := be.HoldGoing([]string{src})
	_, err := TellAllMovedAway(be, resident, []string{src}, "node-b")
	release()
	if err == nil {
		t.Fatal("the busy agent's error was lost")
	}
	if !slices.Equal(resident.asked, []string{aria}) {
		t.Fatalf("asked %v", resident.asked)
	}
	log, _ := be.OpenFigIR(aria)
	for _, e := range log.Read() {
		if m := e.Payload.Study; m != nil && !m.Began && m.FormID == src {
			t.Fatalf("the move wrote a told record at LT %d for a studier whose agent holds the tell", e.LT)
		}
	}
}

// A crash lands between the told record and its row. The move lets go again
// after the restart: the told record already in the log is completed, not
// skipped, so the studier still gets the death and the tail.
func TestATellCutBeforeItsRowIsCompletedWhenTheMoveLetsGoAgain(t *testing.T) {
	dir := t.TempDir()
	first, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, aria := movedFixtureOn(t, first)
	release := first.HoldGoing([]string{src})
	if _, err := first.MarkMovedAway(src, "node-b"); err != nil {
		t.Fatal(err)
	}
	log, _ := first.OpenFigIR(aria)
	undo := first.ObserveForAppend(aria, src)
	if _, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role: message.RoleInput, Study: &message.StudyMark{FormID: src}}}); err != nil {
		t.Fatal(err)
	}
	undo()
	release()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	be, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	release = be.HoldGoing([]string{src})
	if err := TellMovedAway(be, src, "node-b"); err != nil {
		t.Fatal(err)
	}
	release()
	deaths, sawTail, to := deathsOf(t, be, aria, src)
	if deaths != 1 || to != `"node-b"` {
		t.Fatalf("deaths %d, destination %s", deaths, to)
	}
	if !sawTail {
		t.Fatal("the change made just before the move was never told")
	}
	log, _ = be.OpenFigIR(aria)
	told := 0
	for _, e := range log.Read() {
		if m := e.Payload.Study; m != nil && !m.Began && m.FormID == src {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("%d told records for one move", told)
	}
}
