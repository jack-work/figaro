package formdelta

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

func TestAWindowBelowTheFloorIsTheNetDiffFromWhatTheStudierWasShown(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return RecordDelivered(be, id, log, e)
	})
	src, _, err := be.CreateForm("", patchOf(map[string]string{"gone": `"soon"`, "kept": `"same"`, "moved": `"old"`}))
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
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log, message.RoleInput)
	pad := strings.Repeat("x", 1024)
	if _, err := be.ApplyForm(src, form.Build(form.Snapshot{}, nil, []string{"gone"})); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"churn": fmt.Sprintf(`"%d %s"`, i, pad)})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"moved": `"new"`})); err != nil {
		t.Fatal(err)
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
	e := appendRecord(t, log, message.RoleOutput)
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(e.LT)
	if !ok || len(row.Payload) != 1 {
		t.Fatalf("no row for the window that fell below the floor")
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	if d, ok := ds[src+".⟳"]; !ok || d.Event != livedoc.FormResync {
		t.Fatalf("the window is not marked as a resync: %v", ds)
	}
	if d, ok := ds[src+".gone"]; !ok || d.Event != livedoc.FormRemoved {
		t.Fatalf("a key removed in the gap was not told: %+v", ds[src+".gone"])
	}
	if d := ds[src+".moved"]; string(d.Value) != `"new"` || string(d.Prev) != `"old"` {
		t.Fatalf("moved: %s -> %s, want old -> new", d.Prev, d.Value)
	}
	if _, ok := ds[src+".kept"]; ok {
		t.Fatal("a key the studier already had unchanged is told again")
	}
}
