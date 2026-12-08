package formdelta

import (
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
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
