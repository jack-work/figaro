package formdelta

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

type goneDrops struct {
	*store.XwalBackend
	drops []string
}

func (g *goneDrops) DropGoneStudy(aria, fid string) error {
	g.drops = append(g.drops, fid)
	return nil
}

type goneLog struct {
	arialog.Log[message.Message]
	fid  string
	gone map[uint64]bool
}

func (l goneLog) mark(e arialog.Entry[message.Message]) arialog.Entry[message.Message] {
	if !l.gone[e.LT] {
		return e
	}
	vs := map[string]uint64{}
	for k, v := range e.StudyVersions {
		if k != l.fid {
			vs[k] = v
		}
	}
	e.StudyVersions, e.StudyGone = vs, []string{l.fid}
	return e
}

func (l goneLog) ReadPage(from, to uint64, n int) ([]arialog.Entry[message.Message], int) {
	es, more := l.Log.ReadPage(from, to, n)
	for i := range es {
		es[i] = l.mark(es[i])
	}
	return es, more
}

func rowAt(t *testing.T, be *store.XwalBackend, aria string, lt uint64) (map[string]livedoc.FormDelta, bool) {
	t.Helper()
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(lt)
	if !ok || len(row.Payload) != 1 {
		return nil, false
	}
	var ds map[string]livedoc.FormDelta
	if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
		t.Fatal(err)
	}
	return ds, true
}

func TestAStudiedFormThatIsGoneDiesOnceAndItsReturnStartsWhole(t *testing.T) {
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
	raw, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	log := goneLog{Log: raw, fid: src, gone: map[uint64]bool{}}
	gb := &goneDrops{XwalBackend: be}
	deliver := func(gone bool) uint64 {
		e := appendRecord(t, raw, message.RoleOutput)
		log.gone[e.LT] = gone
		if err := RecordDelivered(gb, aria, log, log.mark(e)); err != nil {
			t.Fatal(err)
		}
		return e.LT
	}
	deliver(false)
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v2"`})); err != nil {
		t.Fatal(err)
	}
	died := deliver(true)
	ds, ok := rowAt(t, be, aria, died)
	if !ok || ds[src].Event != livedoc.FormDeleted {
		t.Fatalf("the first record after the form left has no death: %v", ds)
	}
	if len(gb.drops) != 1 || gb.drops[0] != src {
		t.Fatalf("the study was not ended after its death: %v", gb.drops)
	}
	again := deliver(true)
	if ds, ok := rowAt(t, be, aria, again); ok && ds[src].Event == livedoc.FormDeleted {
		t.Fatalf("a form already told gone died again: %v", ds)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"k": `"v3"`})); err != nil {
		t.Fatal(err)
	}
	back := deliver(false)
	ds, ok = rowAt(t, be, aria, back)
	if !ok {
		t.Fatal("the returned form's first record has no row")
	}
	if d, ok := ds[src+".brief"]; !ok || string(d.Value) != `"b"` {
		t.Fatalf("the returned form does not start from its whole state (the old cursor leaked): %v", ds)
	}
}
