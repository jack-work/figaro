package angelus

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

// The bundled root moves on every upgrade; the dirty flag must follow it, and
// an unchanged root must leave the record alone.
func TestBundledSkillsMoveMarksTheDefaultFormDirty(t *testing.T) {
	dir := t.TempDir()
	backend, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatalf("backend: %v", err)
	}
	defer backend.Close()

	rec := &store.DefaultFormRecord{
		FormID: "@deadbeef", BirthHash: "h", BirthVersion: 3,
		BundledRoot: "/nix/store/OLD-figaro-0.23.0/share/figaro",
	}
	if err := backend.SaveDefaultForm(rec); err != nil {
		t.Fatalf("save: %v", err)
	}

	h := &handlers{angelus: &Angelus{Backend: backend}}
	h.noticeUpgrade()

	got, err := backend.LoadDefaultForm()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !got.Dirty {
		t.Fatal("a moved bundled root must mark the default form for recomputation")
	}
	if got.BundledRoot == rec.BundledRoot {
		t.Fatal("the new root must be recorded, or every boot re-dirties it")
	}
	if got.FormID != "@deadbeef" || got.BirthHash != "h" {
		t.Fatalf("the record was otherwise disturbed: %+v", got)
	}

	// Second boot, same binary: nothing to notice.
	got.Dirty = false
	if err := backend.SaveDefaultForm(got); err != nil {
		t.Fatalf("save: %v", err)
	}
	h.noticeUpgrade()
	again, err := backend.LoadDefaultForm()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if again.Dirty {
		t.Fatal("an unchanged root must leave the pointer clean: the reuse is the prompt cache")
	}
}

// A default form that was deleted while somebody studies it is still in the
// store, as a husk that takes no birth. The next figaro is born under a new
// one, as it is when the old one is gone altogether.
func TestADefaultFormThatWasDeletedIsMintedAgain(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	ensure := func() string {
		t.Helper()
		body := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}, nil)
		id, err := hs.h.ensureDefaultForm(b, body, "d")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := ensure()
	if again := ensure(); again != first {
		t.Fatalf("a default form nobody touched was minted again: %s, then %s", first, again)
	}
	studier, err := b.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.StudyForm(studier, first, nil); err != nil {
		t.Fatal(err)
	}
	if err := hs.h.RemoveAria(first, false); err != nil {
		t.Fatal(err)
	}
	if !b.IsHusk(first) {
		t.Fatal("the fixture has no husk")
	}
	next := ensure()
	if next == first {
		t.Fatal("the deleted default form is still the default form")
	}
	birth := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"next"`)}, nil)
	if _, _, err := b.ForkWith(next, 0, birth); err != nil {
		t.Fatalf("a birth under the default form: %v", err)
	}
}
