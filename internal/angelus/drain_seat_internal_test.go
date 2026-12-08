package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
)

func TestASuccessionPartyDormantDuringTheDrainIsReachedThroughItsSpool(t *testing.T) {
	dir := t.TempDir()
	backend, err := store.NewXwalBackend(filepath.Join(dir, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { backend.Close() })
	outfit, err := backend.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	dormant, err := backend.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{RuntimeDir: t.TempDir(), Backend: backend, SpoolDir: filepath.Join(dir, "spool")})
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	hs := NewHandlers(ServerConfig{Angelus: a, Config: loaded, Ctx: context.Background()})
	a.Registry.SetDraining()

	p, err := hs.h.successionParty(hs.h.ownerContext(), dormant)
	if err != nil {
		t.Fatalf("a dormant succession party during the drain: %v", err)
	}
	if err := p.SubmitSuccessionPrompt("old", "the succession failed", false); err != nil {
		t.Fatal(err)
	}
	note, _ := json.Marshal("marked")
	if err := p.ApplySuccession(form.Build(form.Snapshot{}, map[string]json.RawMessage{"note": note}, nil)); err != nil {
		t.Fatal(err)
	}
	spooled, err := os.ReadFile(filepath.Join(dir, "spool", dormant+".json"))
	if err != nil || !strings.Contains(string(spooled), "the succession failed") {
		t.Fatalf("the page is not in the dormant aria's spool: %s (%v)", spooled, err)
	}
	snap, err := backend.FormState(dormant)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("note"); v == nil || *v != "marked" {
		t.Fatalf("the succession's form write did not land: %v", v)
	}
	if a.Registry.Get(dormant) != nil {
		t.Fatal("the drain woke the dormant aria")
	}
}

func TestASendToADormantLogDuringTheDrainIsRefused(t *testing.T) {
	dir := t.TempDir()
	backend, err := store.NewXwalBackend(filepath.Join(dir, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { backend.Close() })
	kind, _ := json.Marshal(form.KindLog)
	outfit, err := backend.CreateOutfit("log", form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KindKey: kind}, nil))
	if err != nil {
		t.Fatal(err)
	}
	log, err := backend.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{RuntimeDir: t.TempDir(), Backend: backend, SpoolDir: filepath.Join(dir, "spool")})
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	hs := NewHandlers(ServerConfig{Angelus: a, Config: loaded, Ctx: context.Background()})
	a.Registry.SetDraining()

	params, _ := json.Marshal(rpc.QuaRequest{Text: "an entry", Exact: true})
	_, handled, err := hs.h.holdQuaWhileDraining(context.Background(), log, params)
	if !handled || !errors.Is(err, figaro.ErrStopping) {
		t.Fatalf("a send to a dormant log during the drain: handled %v, %v; want the stop's refusal", handled, err)
	}
	if a.Spool.Holds(log) {
		t.Fatal("a send to a log was spooled")
	}
}

// A held prompt is replayed by the next daemon with nothing left of the
// caller but its name, so its form patch could not be judged again on the
// form it lands on. While draining, the daemon holds a form-changing prompt
// only from the owner; anyone else is told to send it again after the
// restart. Plain prompts are held from anyone.
func TestADrainHoldsAFormChangingPromptOnlyFromTheOwner(t *testing.T) {
	dir := t.TempDir()
	backend, err := store.NewXwalBackend(filepath.Join(dir, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { backend.Close() })
	outfit, err := backend.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	dormant, err := backend.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{RuntimeDir: t.TempDir(), Backend: backend, SpoolDir: filepath.Join(dir, "spool")})
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	hs := NewHandlers(ServerConfig{Angelus: a, Config: loaded, Ctx: context.Background()})
	a.Registry.SetDraining()

	note := form.Build(form.Snapshot{}, map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}, nil)
	hold := func(ctx context.Context, req rpc.QuaRequest) error {
		params, _ := json.Marshal(req)
		_, handled, err := hs.h.holdQuaWhileDraining(ctx, dormant, params)
		if !handled {
			t.Fatal("the drain did not take the prompt")
		}
		return err
	}
	stranger := as("someone-else")
	for name, req := range map[string]rpc.QuaRequest{
		"a form patch":   {Text: "go", Form: &rpc.FormInput{Patch: &note}},
		"context writes": {Text: "go", Form: &rpc.FormInput{Context: map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}}},
	} {
		err := hold(stranger, req)
		if err == nil || !strings.Contains(err.Error(), "drain") || !strings.Contains(err.Error(), "after the restart") {
			t.Fatalf("a non-owner prompt carrying %s during the drain: %v", name, err)
		}
	}
	if a.Spool.Holds(dormant) {
		t.Fatal("a refused prompt was spooled")
	}
	if err := hold(stranger, rpc.QuaRequest{Text: "a plain prompt"}); err != nil {
		t.Fatalf("a non-owner's plain prompt during the drain: %v", err)
	}
	if err := hold(hs.h.ownerContext(), rpc.QuaRequest{Text: "go", Form: &rpc.FormInput{Patch: &note}}); err != nil {
		t.Fatalf("the owner's form-changing prompt during the drain: %v", err)
	}
	if !a.Spool.Holds(dormant) {
		t.Fatal("nothing was spooled")
	}
}
