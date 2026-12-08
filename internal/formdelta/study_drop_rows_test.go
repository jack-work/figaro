package formdelta

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

func TestADroppedStudysRowsAreKeptWithTheirDeltas(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return RecordDelivered(be, id, log, e)
	})
	src, _, err := be.CreateForm("", patchOf(map[string]string{"brief": `"b"`}))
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
	var shown []uint64
	for i := 0; i < 300; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": fmt.Sprintf(`"%d %s"`, i, pad)})); err != nil {
			t.Fatal(err)
		}
		shown = append(shown, appendRecord(t, log, message.RoleOutput).LT)
	}
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, nil)
	if _, err := be.RetainForms(context.Background(), false, 0); err != nil {
		t.Fatal(err)
	}
	PerRecord(be, aria, log.Read())
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	empty, full := 0, 0
	for _, lt := range shown[:len(shown)/2] {
		e, ok := rows.Lookup(lt)
		if !ok || len(e.Payload) != 1 {
			continue
		}
		var d map[string]json.RawMessage
		if json.Unmarshal(e.Payload[0], &d) == nil && len(d) == 0 {
			empty++
		} else {
			full++
		}
	}
	t.Logf("rows: %d with deltas, %d empty, of %d sampled", full, empty, len(shown)/2)
	if full == 0 {
		t.Fatal("vacuous: no sampled record has a row with deltas")
	}
	if empty > 0 {
		t.Fatalf("%d records that showed a studied step are kept as empty study rows: the source history was collected after the drop and before the first read", empty)
	}
}
