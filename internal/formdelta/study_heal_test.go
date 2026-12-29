package formdelta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

func TestAReaderPageAcrossAGapLeavesTheGapForTheHealer(t *testing.T) {
	be := backend(t)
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
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(be, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	var es []arialog.Entry[message.Message]
	for i := 0; i < 2; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": fmt.Sprintf(`"%d"`, i)})); err != nil {
			t.Fatal(err)
		}
		es = append(es, appendRecord(t, log, message.RoleOutput))
	}
	gap, later := es[0], es[1]
	PerRecordFrom(be, aria, SeedFrom(gap), []arialog.Entry[message.Message]{later})
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	if _, wrote := rows.Lookup(later.LT); wrote {
		t.Fatalf("a reader's page wrote the row of record %d past the unhealed gap at %d", later.LT, gap.LT)
	}
	if err := RecordDelivered(be, aria, log, later); err != nil {
		t.Fatalf("the healer could not write the gap once a reader had paged past it: %v", err)
	}
	for _, e := range es {
		if _, ok := rows.Lookup(e.LT); !ok {
			t.Fatalf("record %d has no row after the healer ran", e.LT)
		}
	}
}

func TestAWindowThatCanNeverBeProducedIsMarkedAndLaterRowsGoOn(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`}))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := be.CreateForm("", patchOf(map[string]string{"o": `"o0"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyFormPrivileged(src, form.Build(form.Snapshot{},
		map[string]json.RawMessage{store.KeyHistory: json.RawMessage(`"studied"`)}, nil)); err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(be, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	gap := appendRecord(t, log, message.RoleOutput)
	pad := strings.Repeat("x", 1024)
	for i := 0; i < 200; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"churn": fmt.Sprintf(`"%d %s"`, i, pad)})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := be.SettleDroppedStudy(aria, src); err != nil {
		t.Fatal(err)
	}
	if _, err := be.RetainForms(context.Background(), false, 0); err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, []string{other})
	if _, err := be.ApplyForm(other, patchOf(map[string]string{"o": `"o1"`})); err != nil {
		t.Fatal(err)
	}
	next := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(be, aria, log, next); err != nil {
		t.Fatalf("a delivery stopped on a window that can never be produced: %v", err)
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(gap.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the window that can never be produced at %d has no row", gap.LT)
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[livedoc.ResyncPath(src)]; !ok || d.Event != livedoc.FormResync {
		t.Fatalf("the lost window is not marked resync: %v", ds)
	}
	if _, ok := rows.Lookup(next.LT); !ok {
		t.Fatal("a record that studies only a readable form got no row behind the lost window")
	}
}

func TestAWindowOfAFormThatIsGoneIsMarkedAndDeliveryGoesOn(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := be.CreateForm("", patchOf(map[string]string{"o": `"o0"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(be, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	gap := appendRecord(t, log, message.RoleOutput)
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := be.SettleDroppedStudy(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := hierarchytest.Of(be).Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(src); err == nil {
		t.Fatal("the fixture left a husk: the form is not gone")
	}
	be.SetObservedForms(aria, []string{other})
	if _, err := be.ApplyForm(other, patchOf(map[string]string{"o": `"o1"`})); err != nil {
		t.Fatal(err)
	}
	next := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(be, aria, log, next); err != nil {
		t.Fatalf("a delivery stopped on a window of a form that is gone: %v", err)
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(gap.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the window of the gone form at %d has no row", gap.LT)
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[livedoc.ResyncPath(src)]; !ok || d.Event != livedoc.FormResync {
		t.Fatalf("the window of a gone form is not marked resync: %v", ds)
	}
}

type countingLog struct {
	arialog.Log[message.Message]
	read int
}

func (l *countingLog) ReadPage(from, to uint64, limit int) ([]arialog.Entry[message.Message], int) {
	es, next := l.Log.ReadPage(from, to, limit)
	l.read += len(es)
	return es, next
}

func TestSealsOfRecordsThatDoNotAdvanceTheStudyReadAConstantEach(t *testing.T) {
	be := backend(t)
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
	inner, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	log := &countingLog{Log: inner}
	const n = 400
	for i := 0; i < n; i++ {
		e := appendRecord(t, inner, message.RoleOutput)
		if len(e.StudyVersions) == 0 {
			t.Fatalf("record %d carries no study versions", e.LT)
		}
		if err := RecordDelivered(be, aria, log, e); err != nil {
			t.Fatal(err)
		}
	}
	if log.read > 4*n {
		t.Fatalf("%d seals read %d IR entries: each seal re-reads every record since the study last changed", n, log.read)
	}
}

type flakyStudies struct {
	*store.XwalBackend
	down bool
}

func (f *flakyStudies) Studied(id string) (*store.Studied, error) {
	if f.down {
		return nil, errors.New("studied form briefly unreadable")
	}
	return f.XwalBackend.Studied(id)
}

func TestAWindowNotProducedForNowIsLeftForTheNextDeliveryToWrite(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`}))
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
	fb := &flakyStudies{XwalBackend: be}
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(fb, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	fb.down = true
	held := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(fb, aria, log, held); err == nil {
		t.Fatal("a delivery whose window could not be read reported success")
	}
	fb.down = false
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v2"`})); err != nil {
		t.Fatal(err)
	}
	next := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(fb, aria, log, next); err != nil {
		t.Fatal(err)
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(held.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the held window at %d was never written", held.LT)
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[src+".k"]; !ok || string(d.Value) != `"v1"` {
		t.Fatalf("the window not produced for now was written without its change: %v", ds)
	}
}

type downFor struct {
	*store.XwalBackend
	fid  string
	down bool
}

func (d *downFor) Studied(id string) (*store.Studied, error) {
	if d.down && id == d.fid {
		return nil, errors.New("unreadable for now")
	}
	return d.XwalBackend.Studied(id)
}

func TestASourceUnreadableTooLongIsMarkedAndTheRowsGoOn(t *testing.T) {
	be := backend(t)
	bad, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`, "kept": `"same"`}))
	if err != nil {
		t.Fatal(err)
	}
	good, _, err := be.CreateForm("", patchOf(map[string]string{"o": `"o0"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, bad, nil); err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, good, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	fb := &downFor{XwalBackend: be, fid: bad}
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(fb, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	fb.down = true
	if _, err := be.ApplyForm(bad, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	stuck := appendRecord(t, log, message.RoleOutput)
	var lts []uint64
	for i := 0; i < studyStallBound+4; i++ {
		if _, err := be.ApplyForm(good, patchOf(map[string]string{"o": fmt.Sprintf(`"o%d"`, i+1)})); err != nil {
			t.Fatal(err)
		}
		e := appendRecord(t, log, message.RoleOutput)
		lts = append(lts, e.LT)
		RecordDelivered(fb, aria, log, e)
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows.Lookup(lts[len(lts)-1]); !ok {
		t.Fatalf("after %d deliveries the rows still wait on the unreadable window at %d", len(lts), stuck.LT)
	}
	row, ok := rows.Lookup(stuck.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the window given up at %d has no row", stuck.LT)
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[livedoc.ResyncPath(bad)]; !ok || d.Event != livedoc.FormResync {
		t.Fatalf("the window given up is not marked resync: %v", ds)
	}
	fb.down = false
	if _, err := be.ApplyForm(bad, patchOf(map[string]string{"z": `"later"`})); err != nil {
		t.Fatal(err)
	}
	back := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(fb, aria, log, back); err != nil {
		t.Fatal(err)
	}
	row, ok = rows.Lookup(back.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the first readable window after the marker has no row")
	}
	ds = nil
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[bad+".k"]; !ok || string(d.Value) != `"v1"` {
		t.Fatalf("the first readable window after the marker does not rebaseline: the change it missed is not told: %v", ds)
	}
	if _, ok := ds[bad+".kept"]; ok {
		t.Fatalf("the rebaselined window tells a key the studier was already shown: %v", ds)
	}
}

func TestAGoneFormsResyncRowTellsTheRemoval(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`}))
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
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(be, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	gap := appendRecord(t, log, message.RoleOutput)
	gone := &goneForm{XwalBackend: be, fid: src}
	if err := RecordDelivered(gone, aria, log, gap); err != nil {
		t.Fatal(err)
	}
	rows, _ := be.OpenStudyDeltas(aria)
	row, _ := rows.Lookup(gap.LT)
	var ds map[string]livedoc.FormDelta
	if len(row.Payload) == 1 {
		_ = json.Unmarshal(row.Payload[0], &ds)
	}
	told := false
	for _, d := range ds {
		if d.Form == src && d.Event == livedoc.FormDeleted {
			told = true
		}
	}
	if !told {
		t.Fatalf("a studier still declaring a gone form is told resync only, not its removal: %v", ds)
	}
}

type goneForm struct {
	*store.XwalBackend
	fid string
}

func (g *goneForm) Studied(id string) (*store.Studied, error) {
	if id == g.fid {
		return nil, fmt.Errorf("form %s: %w", id, xwal.ErrUnknownTrunk)
	}
	return g.XwalBackend.Studied(id)
}

func TestASourceThatComesBackQuietIsRebaselinedAtTheNextRecord(t *testing.T) {
	be := backend(t)
	bad, _, err := be.CreateForm("", patchOf(map[string]string{"k": `"v0"`, "kept": `"same"`}))
	if err != nil {
		t.Fatal(err)
	}
	good, _, err := be.CreateForm("", patchOf(map[string]string{"o": `"o0"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, bad, nil); err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, good, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	fb := &downFor{XwalBackend: be, fid: bad}
	e0 := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(fb, aria, log, e0); err != nil {
		t.Fatal(err)
	}
	fb.down = true
	if _, err := be.ApplyForm(bad, patchOf(map[string]string{"k": `"v1"`})); err != nil {
		t.Fatal(err)
	}
	stuck := appendRecord(t, log, message.RoleOutput)
	var lts []uint64
	for i := 0; i < studyStallBound+4; i++ {
		if _, err := be.ApplyForm(good, patchOf(map[string]string{"o": fmt.Sprintf(`"o%d"`, i+1)})); err != nil {
			t.Fatal(err)
		}
		e := appendRecord(t, log, message.RoleOutput)
		lts = append(lts, e.LT)
		RecordDelivered(fb, aria, log, e)
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows.Lookup(lts[len(lts)-1]); !ok {
		t.Fatalf("after %d deliveries the rows still wait on the unreadable window at %d", len(lts), stuck.LT)
	}
	row, ok := rows.Lookup(stuck.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the window given up at %d has no row", stuck.LT)
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[livedoc.ResyncPath(bad)]; !ok || d.Event != livedoc.FormResync {
		t.Fatalf("the window given up is not marked resync: %v", ds)
	}
	fb.down = false
	back := appendRecord(t, log, message.RoleOutput)
	if err := RecordDelivered(fb, aria, log, back); err != nil {
		t.Fatal(err)
	}
	row, ok = rows.Lookup(back.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("the first readable record after the marker has no row though the source changed nothing since")
	}
	ds = nil
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[bad+".k"]; !ok || string(d.Value) != `"v1"` {
		t.Fatalf("a source back and quiet is not rebaselined: the change it missed is not told: %v", ds)
	}
	if fb.StudyRebaseOwed(aria, bad) {
		t.Fatal("the rebase stays owed after the rebaselined row")
	}
	entries, _ := log.ReadPage(1, back.LT+1, int(back.LT+1))
	view := PerRecord(fb, aria, entries)
	if d, ok := view[back.LT][bad+".k"]; !ok || string(d.Value) != `"v1"` {
		t.Fatalf("the reader's view of the record does not carry the rebaseline the row holds: %v", view[back.LT])
	}
}
