package formdelta

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

type countingBackend struct {
	*store.XwalBackend
	mu     sync.Mutex
	opened int
}

func (c *countingBackend) Studied(id string) (*store.Studied, error) {
	c.mu.Lock()
	c.opened++
	c.mu.Unlock()
	return c.XwalBackend.Studied(id)
}

func studiedLog(t *testing.T, turns int) (*store.XwalBackend, string, string) {
	t.Helper()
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
	appendRecord(t, log, message.RoleInput)
	for i := 0; i < turns; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": fmt.Sprintf(`"%d"`, i)})); err != nil {
			t.Fatal(err)
		}
		appendRecord(t, log, message.RoleOutput)
	}
	return be, aria, src
}

func TestAStudiedWindowIsFoldedOnceByTheHealerAndReadBackAfter(t *testing.T) {
	be, aria, _ := studiedLog(t, 6)
	log, _ := be.OpenFigIR(aria)
	cb := &countingBackend{XwalBackend: be}
	first := PerRecord(cb, aria, log.Read())
	if err := Materialize(cb, aria, log.Read()); err != nil {
		t.Fatal(err)
	}
	if cb.opened == 0 {
		t.Fatal("neither the read nor the healer folded the studied form")
	}
	cb.opened = 0
	again := PerRecord(cb, aria, log.Read())
	if cb.opened != 0 {
		t.Fatalf("a read after the healer opened the studied form %d times: the rows were not kept", cb.opened)
	}
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("the rows read back differ from the fold:\n%+v\n%+v", first, again)
	}
}

func TestStudyRowsSurviveTheStudiedFormsDelete(t *testing.T) {
	be, aria, src := studiedLog(t, 3)
	log, _ := be.OpenFigIR(aria)
	first := PerRecord(be, aria, log.Read())
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := hierarchytest.Of(be).Remove(src, false); err != nil {
		t.Fatal(err)
	}
	again := PerRecord(be, aria, log.Read())
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("what a figaro was shown changed when the form went:\n%+v\n%+v", first, again)
	}
}

func TestConcurrentHealsAgreeWithTheReads(t *testing.T) {
	be, aria, _ := studiedLog(t, 8)
	log, _ := be.OpenFigIR(aria)
	var wg sync.WaitGroup
	results := make([]map[uint64]map[string]livedoc.FormDelta, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := Materialize(be, aria, log.Read()); err != nil {
				t.Error(err)
			}
			results[i] = PerRecord(be, aria, log.Read())
		}(i)
	}
	wg.Wait()
	cb := &countingBackend{XwalBackend: be}
	after := PerRecord(cb, aria, log.Read())
	if cb.opened != 0 {
		t.Fatalf("after racing heals the form was folded again (%d)", cb.opened)
	}
	for i, r := range results {
		if !reflect.DeepEqual(r, after) {
			t.Fatalf("racing read %d differs from the kept rows:\n%+v\n%+v", i, r, after)
		}
	}
}

func TestABigStudyWindowIsBoundedToTheDeltaLimitWithOneElidedRow(t *testing.T) {
	be := backend(t)
	big := map[string]string{}
	for i := 0; i < 400; i++ {
		big[fmt.Sprintf("ent.i%05d.title", i)] = fmt.Sprintf(`"%s"`, strings.Repeat("x", 100))
	}
	src, _, err := be.CreateForm("", patchOf(big))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log, message.RoleInput)
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	e := appendRecord(t, log, message.RoleOutput)

	got := PerRecord(be, aria, log.Read())[e.LT]
	el, ok := got[src+".…"]
	if !ok || el.Event != livedoc.FormElided {
		t.Fatalf("no elided row among %d rows", len(got))
	}
	spent := map[string]int{}
	for k, d := range got {
		if d.Event != livedoc.FormElided {
			owner, _, _ := strings.Cut(k, ".")
			spent[owner] += len(k) + len(d.Value) + len(d.Prev)
		}
	}
	for formID, n := range spent {
		if n > form.DefaultDeltaBytes {
			t.Fatalf("the rows of %s hold %d bytes, want at most the %d byte limit", formID, n, form.DefaultDeltaBytes)
		}
	}
	if spent[src] == 0 {
		t.Fatal("no row of the studied form was shown")
	}
	shown := 0
	for k := range got {
		if strings.HasPrefix(k, src+".ent.") {
			shown++
		}
	}
	if shown+el.Count < 400 || el.Count >= 400 {
		t.Fatalf("%d keys shown and %d elided of 400", shown, el.Count)
	}
	if want := form.ElisionHint(src, el.Count); string(el.Value) != fmt.Sprintf("%q", want) {
		t.Fatalf("hint %s, want %q", el.Value, want)
	}
}

func TestStudyRowsAreWrittenWhenTheRecordIsDeliveredBeforeAnyRead(t *testing.T) {
	be, aria, src := studiedLog(t, 0)
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return RecordDelivered(be, id, log, e)
	})
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": `"delivered"`})); err != nil {
		t.Fatal(err)
	}
	e := appendRecord(t, log, message.RoleInput)
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows.Lookup(e.LT)
	if !ok || len(row.Payload) != 1 || !bytes.Contains(row.Payload[0], []byte("delivered")) {
		t.Fatalf("record %d has no study row at delivery: %+v", e.LT, row)
	}
}

func TestAnEarlyPageOfALongLogFindsItsRowsByRecord(t *testing.T) {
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
	for i := 0; i < 60; i++ {
		if i%3 == 0 {
			if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": fmt.Sprintf(`"%d"`, i)})); err != nil {
				t.Fatal(err)
			}
		}
		appendRecord(t, log, message.RoleInput)
	}
	entries := log.Read()
	if err := Materialize(be, aria, entries); err != nil {
		t.Fatal(err)
	}
	seed := SeedFrom(entries[2])
	cb := &countingBackend{XwalBackend: be}
	first := PerRecordFrom(cb, aria, seed, entries[3:15])
	if cb.opened != 0 {
		t.Fatalf("an early page of a long log opened the studied form %d times: its rows were looked up by the wrong number", cb.opened)
	}
	if len(first) == 0 {
		t.Fatal("the page carried no deltas: the fixture proves nothing")
	}
}

func TestEveryRecordKeepsOneStudyRow(t *testing.T) {
	be, aria, _ := studiedLog(t, 8)
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return RecordDelivered(be, id, log, e)
	})
	log, _ := be.OpenFigIR(aria)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Materialize(be, aria, log.Read())
		}()
	}
	wg.Wait()
	appendRecord(t, log, message.RoleInput)
	PerRecord(be, aria, log.Read())
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]int{}
	for _, r := range store.StudyRowsBetween(rows, 0, ^uint64(0)) {
		seen[r.FigaroLT]++
	}
	for lt, n := range seen {
		if n != 1 {
			t.Fatalf("record %d holds %d study rows, want 1", lt, n)
		}
	}
}

func TestARowMissedAtSealIsWrittenByTheNextDelivery(t *testing.T) {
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
	appendRecord(t, log, message.RoleInput)
	for i := 0; i < 3; i++ {
		if _, err := be.ApplyForm(src, patchOf(map[string]string{"step": fmt.Sprintf(`"%d"`, i)})); err != nil {
			t.Fatal(err)
		}
		e := appendRecord(t, log, message.RoleOutput)
		if i == 1 {
			continue
		}
		if err := RecordDelivered(be, aria, log, e); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := be.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	prev := uint64(0)
	for _, r := range store.StudyRowsBetween(rows, 0, ^uint64(0)) {
		if r.FigaroLT <= prev {
			t.Fatalf("rows out of order: %d after %d", r.FigaroLT, prev)
		}
		prev = r.FigaroLT
	}
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := Materialize(be, aria, log.Read()); err != nil {
		t.Errorf("settle cannot materialize the record whose row was missed at seal: %v", err)
	}
}
