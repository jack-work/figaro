package formdelta

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/store"
)

func change(t *testing.T, be *store.XwalBackend, id string, set map[string]string, drops ...string) {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range set {
		raw[k] = json.RawMessage(v)
	}
	snap, err := be.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(id, form.Build(snap, raw, drops)); err != nil {
		t.Fatal(err)
	}
}

func wideSet(z string) map[string]string {
	set := map[string]string{"z": z}
	for i := range 80 {
		set[fmt.Sprintf("k%03d", i)] = `"` + strings.Repeat(z[1:2], 150) + `"`
	}
	return set
}

func TestARowIsKeptWholeAndCutAtTheRead(t *testing.T) {
	be, id, src := studiedLog(t, 0)
	log, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatal(err)
	}
	change(t, be, src, wideSet(`"wide"`))
	e := appendRecord(t, log, message.RoleOutput)
	fresh := PerRecord(be, id, log.Read())[e.LT]
	if err := Materialize(be, id, log.Read()); err != nil {
		t.Fatal(err)
	}
	rows, err := be.OpenStudyDeltas(id)
	if err != nil {
		t.Fatal(err)
	}
	kept, ok := rows.Lookup(e.LT)
	if !ok {
		t.Fatal("no row was written")
	}
	row, err := store.DecodeStudyRow(kept.Payload[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(row.Deltas) != 81 {
		t.Fatalf("the row holds %d of 81 keys", len(row.Deltas))
	}
	read := PerRecord(be, id, log.Read())[e.LT]
	if len(read) >= 81 || read[src+livedoc.ElidedSuffix].Count != 82-len(read) {
		t.Fatalf("the read shows %d entries and hides %d of 81 keys", len(read), read[src+livedoc.ElidedSuffix].Count)
	}
	if len(fresh) != len(read) {
		t.Fatalf("the read before the row shows %d entries, the one behind it %d", len(fresh), len(read))
	}
}

func TestWhatWasDeliveredIsReadInTheOrderItHappened(t *testing.T) {
	be, id, src := studiedLog(t, 0)
	log, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatal(err)
	}
	change(t, be, src, map[string]string{"queue.x.state": `"open"`, "queue.x.note": `"n"`, "flat.a": `1`})
	appendRecord(t, log, message.RoleOutput)
	change(t, be, src, map[string]string{"queue.x.note": `"m"`})
	change(t, be, src, nil, "queue.x")
	change(t, be, src, map[string]string{"queue.x.state": `"new"`})
	change(t, be, src, map[string]string{"flat.a": `2`})
	change(t, be, src, map[string]string{"flat": `"whole"`})
	e := appendRecord(t, log, message.RoleOutput)
	if err := Materialize(be, id, log.Read()); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		view, ok := deliveredView(be, id, src, e.LT+1)
		if !ok {
			t.Fatal("the delivered view cannot be read")
		}
		for key, want := range map[string]string{"queue.x.state": `"new"`, "flat": `"whole"`} {
			if got, _ := view.Get(key); string(got) != want {
				t.Fatalf("%s reads %s, want %s", key, got, want)
			}
		}
		if got, held := view.Get("queue.x.note"); held {
			t.Fatalf("queue.x.note reads %s and was removed", got)
		}
	}
}
