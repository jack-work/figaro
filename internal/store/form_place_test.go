package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Durable forms, step 1 (proposals/durable-forms.md): the store's writer enforces the
// placement fence that step 0's clients only promised to honour.

func placeForm(t *testing.T) (*XwalBackend, string, string) {
	t.Helper()
	root := t.TempDir()
	be, err := NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := be.CreateForm("", patchOf(t, map[string]string{
		"place.owner": `"A"`, "place.epoch": `1`, "w.seed": `0`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return be, id, root
}

func lockUntil(t *testing.T, be *XwalBackend, id string, until time.Time) {
	t.Helper()
	v := fmt.Sprintf(`{"to":"B","epoch":2,"until":%.3f}`, float64(until.UnixMilli())/1000)
	if _, err := be.ApplyFormWrite(id, FormWrite{Patch: patchOf(t, map[string]string{"place.lock": v})}); err != nil {
		t.Fatalf("taking the fence: %v", err)
	}
}

func dataWrite(t *testing.T, be *XwalBackend, id, val string) error {
	t.Helper()
	_, err := be.ApplyFormWrite(id, FormWrite{Patch: patchOf(t, map[string]string{"w.k": val})})
	return err
}

func TestAFormWithNoFenceTakesDataWrites(t *testing.T) {
	be, id, _ := placeForm(t)
	defer be.Close()
	if err := dataWrite(t, be, id, `1`); err != nil {
		t.Fatalf("an unfenced data write was refused: %v", err)
	}
}

func TestALiveFenceRefusesADataWriteAsRetryableMoving(t *testing.T) {
	be, id, _ := placeForm(t)
	defer be.Close()
	lockUntil(t, be, id, time.Now().Add(time.Minute))
	err := dataWrite(t, be, id, `1`)
	if !errors.Is(err, ErrFormMoving) {
		t.Fatalf("a data write under a live fence: got %v, want %v", err, ErrFormMoving)
	}
	if !strings.Contains(err.Error(), "B") {
		t.Fatalf("the MOVING error does not name the destination: %v", err)
	}
	if got := stateKey(t, be, id, "w.k"); got != "" {
		t.Fatalf("the refused write landed: w.k=%s", got)
	}
}

func TestAPlacementOnlyWritePassesALiveFence(t *testing.T) {
	be, id, _ := placeForm(t)
	defer be.Close()
	lockUntil(t, be, id, time.Now().Add(time.Minute))
	if _, err := be.ApplyFormWrite(id, FormWrite{Patch: patchOf(t, map[string]string{"place.owner": `"A"`, "place.epoch": `1`})}); err != nil {
		t.Fatalf("the mover's own placement write was refused under its fence: %v", err)
	}
}

func TestAnExpiredFenceLetsDataWritesThrough(t *testing.T) {
	be, id, _ := placeForm(t)
	defer be.Close()
	lockUntil(t, be, id, time.Now().Add(-time.Second))
	if err := dataWrite(t, be, id, `1`); err != nil {
		t.Fatalf("an expired fence (rollback by expiry) still refused a write: %v", err)
	}
}

func TestATombstoneRefusesEveryDataWriteAfterTheCut(t *testing.T) {
	be, id, _ := placeForm(t)
	defer be.Close()
	if err := dataWrite(t, be, id, `1`); err != nil {
		t.Fatalf("control: a write before the cut was refused: %v", err)
	}
	moved := patchOf(t, map[string]string{"place.moved": `{"to":"B","form":"@b1","epoch":2}`})
	if _, err := be.ApplyFormWrite(id, FormWrite{Patch: moved}); err != nil {
		t.Fatalf("writing the tombstone: %v", err)
	}
	err := dataWrite(t, be, id, `2`)
	if !errors.Is(err, ErrFormMovedAway) {
		t.Fatalf("a data write to the old owner after the cut: got %v, want %v", err, ErrFormMovedAway)
	}
	for _, want := range []string{"B", "@b1", "epoch 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the moved-away error does not name %q: %v", want, err)
		}
	}
	if errors.Is(err, ErrFormMoved) || !strings.Contains(err.Error(), "form moved") {
		t.Fatalf("the moved-away error must read 'form moved' (a client re-reads and forwards) yet not be the retryable version race %v: %v", ErrFormMoved, err)
	}
	if got := stateKey(t, be, id, "w.k"); got != "1" {
		t.Fatalf("the old owner's data changed after the cut: w.k=%s", got)
	}
}

func TestTheFenceSurvivesAStoreReopen(t *testing.T) {
	be, id, root := placeForm(t)
	lockUntil(t, be, id, time.Now().Add(time.Minute))
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	be, err := NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	if err := dataWrite(t, be, id, `1`); !errors.Is(err, ErrFormMoving) {
		t.Fatalf("after a reopen the fence no longer holds: got %v, want %v", err, ErrFormMoving)
	}
}
