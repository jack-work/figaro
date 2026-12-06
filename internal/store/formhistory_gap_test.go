package store

import (
	"testing"

	"github.com/jack-work/figaro/api/form"
)

// Gap found by the form-history lane: a libretto that falls behind its source
// (a restart before anyone studies again, or a subscriber overflow) reseeds
// with the source's keys only, so a key the source removed meanwhile stays in
// the copy forever.
func TestALibrettoReseedDropsKeysTheSourceRemovedWhileItWasBehind(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"keep": "1", "gone": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Libretto(src); err != nil {
		t.Fatal(err)
	}
	be.Close()

	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, err := again.ApplyForm(src, form.Build(form.Snapshot{}, nil, []string{"gone"})); err != nil {
		t.Fatal(err)
	}
	lib, err := again.Libretto(src)
	if err != nil {
		t.Fatal(err)
	}
	if lib.At() == 0 {
		t.Fatal("the libretto never caught up")
	}
	if _, ok := lib.State().Get("gone"); ok {
		t.Fatalf("the copy at source version %d still holds a key the source removed", lib.At())
	}
}

func TestALibrettoReseedDropsALeafTheSourceTurnedIntoAnEmptyBranch(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"keep": "1", "a.b": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Libretto(src); err != nil {
		t.Fatal(err)
	}
	be.Close()

	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, err := again.ApplyForm(src, form.Build(form.Snapshot{}, nil, []string{"a.b"})); err != nil {
		t.Fatal(err)
	}
	if _, err := again.ApplyForm(src, setPatch(map[string]string{"a.b.c": "2"})); err != nil {
		t.Fatal(err)
	}
	if _, err := again.ApplyForm(src, form.Build(form.Snapshot{}, nil, []string{"a.b.c"})); err != nil {
		t.Fatal(err)
	}
	lib, err := again.Libretto(src)
	if err != nil {
		t.Fatal(err)
	}
	if raw, ok := lib.State().Get("a.b"); ok && string(raw) == `"1"` {
		t.Fatalf("the copy at source version %d still holds a.b = %s, a leaf the source no longer has", lib.At(), raw)
	}
}
