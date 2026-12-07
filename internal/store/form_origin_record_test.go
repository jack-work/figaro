package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func formRecordsOf(t *testing.T, b *XwalBackend, id string) []formRecord {
	t.Helper()
	f, err := b.form(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []formRecord
	if err := f.log.RangePatches(1, 0, func(_ uint64, payload []byte) error {
		var r formRecord
		if err := json.Unmarshal(payload, &r); err != nil {
			return err
		}
		out = append(out, r)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAWriteRecordsTheWritingAriaAndTheRolesItHeld(t *testing.T) {
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	const aria = "0123456789abcdef0123456789abcdef"
	role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"name": json.RawMessage(`"Engineer"`), "target-aria": json.RawMessage(`"` + aria + `"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	board := newBoardForm(t, b)
	if _, err := b.ApplyFormWrite(board, FormWrite{
		Patch:  form.Build(form.Snapshot{}, map[string]json.RawMessage{"state": json.RawMessage(`"claimed"`)}, nil),
		Origin: Origin{Principal: "user:1000", Aria: aria},
	}); err != nil {
		t.Fatal(err)
	}
	recs := formRecordsOf(t, b, board)
	last := recs[len(recs)-1]
	if last.Principal != "user:1000" || last.Aria != aria || !slices.Equal(last.Roles, []string{role}) {
		t.Fatalf("record origin %+v, want aria %s holding %s", last.origin(), aria, role)
	}
}

func TestDaemonWritesNameTheirCause(t *testing.T) {
	checkpointEvery(t, 64, 2)
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	setHistoryShort(t, b, id)
	q, _ := json.Marshal(map[string]any{"x": map[string]string{"state": "done", "state_at": "2020-01-01T00:00:00Z"}})
	if _, err := b.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{"queue": q}, nil)); err != nil {
		t.Fatal(err)
	}
	patchBoard(t, b, id, 0, 70)
	settleCheckpoints(t, b, id)
	if n, err := b.SweepQueueEntries(time.Now(), time.Hour); err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
	causes := map[string]bool{}
	for _, r := range formRecordsOf(t, b, id) {
		causes[r.Principal] = true
	}
	for _, want := range []string{"system:checkpoint", "system:queue-sweep"} {
		if !causes[want] {
			t.Fatalf("no record by %s among %v", want, causes)
		}
	}
}
