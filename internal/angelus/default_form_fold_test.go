package angelus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/store"
)

func foldRig(t *testing.T, files map[string]string) (*handlers, string) {
	t.Helper()
	dir := t.TempDir()
	ofit := outfitIn(t, dir, files)
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { backend.Close() })
	return &handlers{angelus: &Angelus{Backend: backend}, config: loaded, outfitter: ofit}, dir
}

// Defends a flag set while a birth is under way: the birth folded the files
// before the reload, so what it saves must not read as up to date.
func TestAFormSavedFromAFoldOlderThanAReloadStaysFlagged(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "default_form_refresh.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Before map[string]string `json:"before"`
		Folds  []struct {
			Name     string `json:"name"`
			Record   string `json:"record"`
			Fold     string `json:"fold"`
			WantFlag bool   `json:"want_flag"`
		} `json:"folds"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Folds {
		t.Run(c.Name, func(t *testing.T) {
			h, dir := foldRig(t, fx.Before)
			backend, ofit := h.angelus.Backend, h.outfitter
			fold, err := h.dressDefault()
			if err != nil {
				t.Fatal(err)
			}
			if c.Record == "flagged" {
				if _, err := h.ensureDefaultForm(backend, fold, "house"); err != nil {
					t.Fatal(err)
				}
				if _, err := h.flagDefaultForm(); err != nil {
					t.Fatal(err)
				}
			}
			if c.Fold == "before the reload" {
				edited := []byte("[system]\nprovider = \"new-provider\"\nmodel = \"new-model\"\n")
				if err := os.WriteFile(filepath.Join(dir, "outfits", "house.toml"), edited, 0o600); err != nil {
					t.Fatal(err)
				}
				ofit.Reload()
				if _, err := h.flagDefaultForm(); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := h.ensureDefaultForm(backend, fold, "house"); err != nil {
				t.Fatal(err)
			}
			rec, err := backend.LoadDefaultForm()
			if err != nil {
				t.Fatal(err)
			}
			if rec.Dirty != c.WantFlag {
				t.Fatalf("flagged = %v, want %v", rec.Dirty, c.WantFlag)
			}
		})
	}
}

// Defends the other order: a flag that read the record before a birth saved a
// new form writes the old pointer back. The figaro born meanwhile keeps its
// parent, and the next birth compares and lands on the files as they are.
func TestAFlagWrittenOverANewFormLeavesItsFigaroAParent(t *testing.T) {
	h, dir := foldRig(t, map[string]string{
		"config.toml":        "default_outfit = \"house\"\n",
		"outfits/house.toml": "[system]\nprovider = \"old-provider\"\nmodel = \"old-model\"\n",
	})
	backend := h.angelus.Backend.(*store.XwalBackend)
	parent := func() string {
		t.Helper()
		fold, err := h.dressDefault()
		if err != nil {
			t.Fatal(err)
		}
		id, err := h.ensureDefaultForm(backend, fold, "house")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	parent()
	edited := []byte("[system]\nprovider = \"new-provider\"\nmodel = \"new-model\"\n")
	if err := os.WriteFile(filepath.Join(dir, "outfits", "house.toml"), edited, 0o600); err != nil {
		t.Fatal(err)
	}
	h.outfitter.Reload()
	late, err := h.flagDefaultForm()
	if err != nil {
		t.Fatal(err)
	}
	under := parent()
	if _, _, err := backend.ForkWith(under, 0, childBirthPatch(form.Patch{}, dir)); err != nil {
		t.Fatal(err)
	}
	if err := backend.SaveDefaultForm(late); err != nil {
		t.Fatal(err)
	}
	backend.CollectSupersededDefaultForms()
	if _, ok := backend.NodeLink(under); !ok {
		t.Fatal("the form a figaro was born under was collected")
	}
	next := parent()
	snap, err := backend.FormState(next)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("system.model"); v == nil || *v != "new-model" {
		t.Fatalf("the next birth's form has model %v, want new-model", v)
	}
	if rec, err := backend.LoadDefaultForm(); err != nil || rec.Dirty || rec.FormID != next {
		t.Fatalf("record %+v (%v), want %s and clean", rec, err, next)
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
