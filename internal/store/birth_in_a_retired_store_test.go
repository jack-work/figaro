package store

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// A birth writes its records through a view. When the front of another form
// is cut in between, the hot store is retired under it, and with a reader
// still in that store the rest of the birth stayed in a buffer: it was
// answered, the figaro started with a short log, and its next record took the
// place of the lost one.
func TestABirthWhoseStoreIsRetiredHalfWayKeepsAllItsRecords(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	outfit, err := be.CreateOutfit("o", message.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	other, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	at := talk(t, be, parent, 1, "alpha")
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"born"`)}, nil)
	control, _, err := be.ForkWith(parent, at, patch)
	if err != nil {
		t.Fatal(err)
	}

	reader, err := be.store.trunks.Head(parent)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	clock := be.store.now
	be.store.now = func() int64 {
		once.Do(func() {
			x, err := be.store.trunks.Head(other)
			if err != nil {
				t.Error(err)
				return
			}
			if err := x.TruncateFront(chanForm, 1); err != nil {
				t.Error(err)
			}
			if err := x.Close(); err != nil {
				t.Error(err)
			}
		})
		return clock()
	}
	child, _, err := be.ForkWith(parent, at, patch)
	be.store.now = clock
	if err != nil {
		t.Fatal(err)
	}

	records := func(be *XwalBackend, id string) []message.Message {
		ir, err := be.OpenFigIR(id)
		if err != nil {
			t.Fatal(err)
		}
		return readAll(ir)
	}
	alike := func(when string, be *XwalBackend) {
		t.Helper()
		if got, want := len(records(be, child)), len(records(be, control)); got != want {
			t.Errorf("%s the figaro has %d records, one that was born in peace has %d", when, got, want)
		}
		a, err := be.FormState(child)
		if err != nil {
			t.Fatal(err)
		}
		b, err := be.FormState(control)
		if err != nil {
			t.Fatal(err)
		}
		mine, _ := a.Get("mantra")
		its, _ := b.Get("mantra")
		if !reflect.DeepEqual(mine, its) {
			t.Errorf("%s its form says %s, want %s", when, mine, its)
		}
	}
	alike("after the birth", be)
	lts := map[string]uint64{}
	for _, id := range []string{child, control} {
		ir, err := be.OpenFigIR(id)
		if err != nil {
			t.Fatal(err)
		}
		lts[id] = put(t, ir, ask(2, "beta"))
	}
	if lts[child] != lts[control] {
		t.Errorf("its first own record got LT %d, want %d", lts[child], lts[control])
	}
	if err := reader.Close(); err != nil {
		t.Errorf("the reader's return: %v", err)
	}
	if err := be.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	alike("after a restart", again)
}
