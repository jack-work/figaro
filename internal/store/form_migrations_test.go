package store

import (
	"slices"
	"testing"
)

func TestALegacyMarkCountsAsAppliedAndIsRecordedOnlyAsAName(t *testing.T) {
	f := schemaFile{GrantsMoved: true, QuotaMirror: true}
	if !f.applied("grants-moved") || !f.applied(quotaMirrorName) {
		t.Fatal("a legacy mark did not count as applied")
	}
	if len(pendingFormMigrations(f)) != 0 {
		t.Fatalf("pending with grants-moved marked: %v", pendingFormMigrations(f))
	}
	f.markApplied()
	if f.GrantsMoved || f.QuotaMirror {
		t.Fatal("a legacy mark is still written")
	}
	if !slices.Contains(f.Applied, "grants-moved") || !slices.Contains(f.Applied, quotaMirrorName) {
		t.Fatalf("applied = %v", f.Applied)
	}
}

func TestPlanStepsNamesEachPendingFormMigration(t *testing.T) {
	root := t.TempDir()
	be, err := NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Applied = nil
	if err := writeSchema(root, f); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanSteps(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range formMigrations {
		if !slices.Contains(plan.Steps, m.Name) {
			t.Fatalf("plan %v does not name %s", plan.Steps, m.Name)
		}
	}
}
