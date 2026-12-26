package formdelta

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/livelog/aria"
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

func TestATurnOfSeveralRecordsShowsNoOlderValueForAKeyALaterRecordLeftOut(t *testing.T) {
	be, id, src := studiedLog(t, 0)
	log, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatal(err)
	}
	change(t, be, src, map[string]string{"z": `"early"`})
	first := appendRecord(t, log, message.RoleOutput)
	change(t, be, src, wideSet(`"wide"`))
	second := appendRecord(t, log, message.RoleOutput)
	change(t, be, src, map[string]string{"k079": `"told"`})
	third := appendRecord(t, log, message.RoleOutput)
	if err := Materialize(be, id, log.Read()); err != nil {
		t.Fatal(err)
	}
	z, line, last := src+".z", src+livedoc.ElidedSuffix, src+".k079"
	for name, attach := range map[string]func(*aria.Turn, map[uint64]map[string]livedoc.FormDelta){
		"show": func(turn *aria.Turn, d map[uint64]map[string]livedoc.FormDelta) {
			turns := []aria.Turn{*turn}
			Attach(turns, d)
			*turn = turns[0]
		},
		"attach": AttachOne,
	} {
		deltas := PerRecord(be, id, log.Read())
		if _, early := deltas[first.LT][z]; !early {
			t.Fatalf("%s: the first record does not show z", name)
		}
		if d := deltas[second.LT]; d[line].Count == 0 || d[z].Value != nil {
			t.Fatalf("%s: the second record is not cut before z", name)
		}
		hidden := deltas[second.LT][line].Count
		turn := aria.Turn{LTs: []uint64{first.LT, third.LT}, Nodes: []livedoc.Node{{
			Type: livedoc.NodeProse, Src: []livedoc.Src{{LT: first.LT}, {LT: second.LT}, {LT: third.LT}},
		}}}
		attach(&turn, map[uint64]map[string]livedoc.FormDelta{
			first.LT: deltas[first.LT], second.LT: deltas[second.LT], third.LT: deltas[third.LT],
		})
		merged := turn.Nodes[0].FormDeltas
		if d, shown := merged[z]; shown {
			t.Errorf("%s: the turn shows z as %s, which a later record of it replaced", name, d.Value)
		}
		if got := string(merged[last].Value); got != `"told"` {
			t.Errorf("%s: k079 reads %s, want the last value", name, got)
		}
		if got := merged[line]; got.Count != hidden-1 || string(got.Value) != fmt.Sprintf("%q", form.ElisionHint(src, hidden-1)) {
			t.Errorf("%s: the line says %d keys are hidden (%s), want %d", name, got.Count, got.Value, hidden-1)
		}
		raw, err := json.Marshal(merged)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"Cut"`, `"cut"`, `"Superseded"`, `"superseded"`, `"window"`} {
			if strings.Contains(string(raw), field) {
				t.Errorf("%s: %s leaves the process", name, field)
			}
		}
	}
}

func TestATurnShowsNothingUnderABranchALaterRecordLeftOut(t *testing.T) {
	be, id, src := studiedLog(t, 0)
	log, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatal(err)
	}
	change(t, be, src, map[string]string{
		"zz.a": `"early"`, "zz.big": `"` + strings.Repeat("b", 3000) + `"`, "yy.a": `"early"`,
	})
	first := appendRecord(t, log, message.RoleOutput)
	change(t, be, src, wideSet(`"wide"`), "zz")
	change(t, be, src, map[string]string{"yy": `"` + strings.Repeat("y", 3000) + `"`})
	second := appendRecord(t, log, message.RoleOutput)
	if err := Materialize(be, id, log.Read()); err != nil {
		t.Fatal(err)
	}
	deltas := PerRecord(be, id, log.Read())
	line := deltas[second.LT][src+livedoc.ElidedSuffix]
	for _, key := range []string{"zz", "yy"} {
		if !slices.Contains(line.Cut, key) {
			t.Fatalf("the second record does not leave %s out: %v", key, line.Cut)
		}
	}
	merged := merge(merge(nil, deltas[first.LT]), deltas[second.LT])
	for _, key := range []string{"zz.a", "zz.big", "yy.a"} {
		if d, shown := merged[src+"."+key]; shown {
			t.Errorf("the turn shows %s as %.40s, and its branch is gone", key, d.Value)
		}
	}
	if got := merged[src+livedoc.ElidedSuffix].Count; got != line.Count {
		t.Errorf("the line says %d keys are hidden, want %d", got, line.Count)
	}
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
