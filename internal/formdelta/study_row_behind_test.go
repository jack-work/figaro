package formdelta

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

// A record whose row can not be written, because a later record has its own,
// is passed once and for all: the next record gets its row, and no append
// walks from that record on again.
func TestARecordBehindALaterRowIsPassedOnce(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", patchOf(map[string]string{"brief": `"b"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, []string{src})
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	missed := appendRecord(t, log, message.RoleInput)
	later := appendRecord(t, log, message.RoleInput)
	if err := be.PutStudyRow(aria, later.LT, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := be.MarkStudyRebase(aria, src, true); err != nil {
		t.Fatal(err)
	}
	if err := RecordDelivered(be, aria, log, missed); err != nil {
		t.Fatalf("the record is owed for ever: %v", err)
	}
	if err := Materialize(be, aria, []arialog.Entry[message.Message]{missed}); err != nil {
		t.Fatalf("the hourly pass owes the record for ever: %v", err)
	}
	if !be.StudyRebaseOwed(aria, src) {
		t.Error("a rebase no row has told counts as told")
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"brief": `"c"`})); err != nil {
		t.Fatal(err)
	}
	next := appendRecord(t, log, message.RoleInput)
	if err := RecordDelivered(be, aria, log, next); err != nil {
		t.Fatal(err)
	}
	if ps, _, resync, ok := be.StudyWindow(aria, later.LT, next.LT, src); !ok || len(ps) == 0 || !resync {
		t.Errorf("the next record: served %v, %d patches, resync %v", ok, len(ps), resync)
	}
	if be.StudyRebaseOwed(aria, src) {
		t.Error("the rebase the next row told is still owed")
	}
}

// The end of a form that no row could tell is not told: its study stands
// until a later row has said it.
func TestAnEndNoRowCouldTellDropsNoStudy(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"brief": `"b"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, []string{src})
	inner, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	drops := &goneDrops{XwalBackend: be}
	log := goneLog{Log: inner, fid: src, gone: map[uint64]bool{}}
	told := appendRecord(t, inner, message.RoleInput)
	if err := RecordDelivered(drops, aria, log, told); err != nil {
		t.Fatal(err)
	}
	missed := appendRecord(t, inner, message.RoleInput)
	later := appendRecord(t, inner, message.RoleInput)
	log.gone[missed.LT], log.gone[later.LT] = true, true
	if err := be.PutStudyRow(aria, later.LT, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := heal(drops, aria, SeedFrom(told), []arialog.Entry[message.Message]{log.mark(missed)}); err != nil {
		t.Fatal(err)
	}
	if len(drops.drops) != 0 {
		t.Errorf("the study is dropped, and nobody was told: %v", drops.drops)
	}
}
