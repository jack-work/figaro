package formdelta

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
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

func TestAReadStudiedWindowIsFoldedOnceAndReadBackAfter(t *testing.T) {
	be, aria, _ := studiedLog(t, 6)
	log, _ := be.OpenFigIR(aria)
	cb := &countingBackend{XwalBackend: be}
	first := PerRecord(cb, aria, log.Read())
	if cb.opened == 0 {
		t.Fatal("the first read did not fold the studied form")
	}
	cb.opened = 0
	again := PerRecord(cb, aria, log.Read())
	if cb.opened != 0 {
		t.Fatalf("the second read opened the studied form %d times: the rows were not kept", cb.opened)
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

func TestConcurrentFirstReadsAgree(t *testing.T) {
	be, aria, _ := studiedLog(t, 8)
	log, _ := be.OpenFigIR(aria)
	var wg sync.WaitGroup
	results := make([]map[uint64]map[string]livedoc.FormDelta, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = PerRecord(be, aria, log.Read())
		}(i)
	}
	wg.Wait()
	cb := &countingBackend{XwalBackend: be}
	after := PerRecord(cb, aria, log.Read())
	if cb.opened != 0 {
		t.Fatalf("after racing first reads the form was folded again (%d)", cb.opened)
	}
	for i, r := range results {
		if !reflect.DeepEqual(r, after) {
			t.Fatalf("racing read %d differs from the kept rows:\n%+v\n%+v", i, r, after)
		}
	}
}
