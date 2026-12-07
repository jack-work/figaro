package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

func plan(t *testing.T, root string) store.Plan {
	t.Helper()
	p, err := store.PlanSteps(root)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAStoreThisBuildWroteHasNoPendingStep(t *testing.T) {
	root := t.TempDir()
	if p := plan(t, root); p.Pending() {
		t.Fatalf("an empty directory plans %v", p.Steps)
	}
	storetest.Conversation(t, root, 3)
	if p := plan(t, root); p.Pending() {
		t.Fatalf("a store this build wrote plans %v", p.Steps)
	}
}

func TestAnOlderStorePlansExactlyWhatItsOpenRuns(t *testing.T) {
	root := t.TempDir()
	storetest.Conversation(t, root, 3)
	storetest.Generation(t, root, 2)
	storetest.DropApplied(t, root)
	p := plan(t, root)
	if want := []string{"runtime-names", "quota-mirror", "grants-moved", "studies-keyed"}; !slices.Equal(p.Steps, want) {
		t.Fatalf("plan %v, want %v", p.Steps, want)
	}
	if p.From.StoreVersion != 2 || p.To.StoreVersion != store.KnownStoreGeneration() || !p.From.Flat {
		t.Fatalf("plan shapes from %+v to %+v", p.From, p.To)
	}
	storetest.Close(t, storetest.Open(t, root))
	if p := plan(t, root); p.Pending() {
		t.Fatalf("after its open the store still plans %v", p.Steps)
	}
}

func TestAFutureStoreIsRefusedByThePlan(t *testing.T) {
	root := t.TempDir()
	storetest.Conversation(t, root, 1)
	storetest.Generation(t, root, 99)
	if _, err := store.PlanSteps(root); !errors.Is(err, store.ErrFutureStore) {
		t.Fatalf("plan of a generation-99 store: %v", err)
	}
}

func TestACopyIsStampedWithTheLivePathInItsDowngradeHint(t *testing.T) {
	dir := t.TempDir()
	live, copy := filepath.Join(dir, "arias"), filepath.Join(dir, "arias.next")
	storetest.Conversation(t, copy, 2)
	storetest.Generation(t, copy, 2)
	if _, err := store.MigrateCopy(copy, live, store.CopyOptions{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(copy, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), store.DowngradeCommand(live)) || strings.Contains(string(raw), "arias.next") {
		t.Fatalf("the copy's sidecar names the wrong store:\n%s", raw)
	}
}

func TestAnUncleanCopyIsLeftUncleanAfterItsClose(t *testing.T) {
	dir := t.TempDir()
	copy := filepath.Join(dir, "arias.next")
	storetest.Conversation(t, copy, 2)
	storetest.Generation(t, copy, 2)
	if err := os.WriteFile(filepath.Join(copy, ".unclean"), []byte("open\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := store.MigrateCopy(copy, filepath.Join(dir, "arias"), store.CopyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Unclean {
		t.Fatal("the copy's open did not report the crash")
	}
	if _, err := os.Stat(filepath.Join(copy, ".unclean")); err != nil {
		t.Fatalf("the copy's Close dropped the crash mark: %v", err)
	}
}

// One guard refuses a store carrying .migration-id, on every open but the
// runner's own open of its copy, which carries the id from its first byte.
func TestOnlyTheRunnersCopyOpensWhileItCarriesTheMigrationID(t *testing.T) {
	dir := t.TempDir()
	live, copy := filepath.Join(dir, "arias"), filepath.Join(dir, "arias.next")
	storetest.Conversation(t, copy, 2)
	storetest.Generation(t, copy, 2)
	if err := os.WriteFile(filepath.Join(copy, ".migration-id"), []byte("3f9c0e5d2b7a41c8a6e2d0b9c4f1a7e3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := store.OpenXwalStore(copy, 0); !errors.Is(err, store.ErrMidMigration) {
		if err == nil {
			st.Close()
		}
		t.Fatalf("OpenXwalStore = %v, want ErrMidMigration", err)
	}
	if be, err := store.NewXwalBackend(copy, 0); !errors.Is(err, store.ErrMidMigration) {
		if err == nil {
			be.Close()
		}
		t.Fatalf("NewXwalBackend = %v, want ErrMidMigration", err)
	}
	if _, err := store.MigrateCopy(copy, live, store.CopyOptions{}); err != nil {
		t.Fatalf("the runner's own copy was refused: %v", err)
	}
}

// A one-way step added to the open but not to PlanSteps would run in place
// on the live store. Every such step stamps the sidecar, so an open of a
// store with nothing planned must leave the sidecar's bytes alone.
func TestAnOpenOfAStoreWithNothingPlannedStampsNothing(t *testing.T) {
	root := t.TempDir()
	storetest.Conversation(t, root, 2)
	if p := plan(t, root); p.Pending() {
		t.Fatalf("setup plans %v", p.Steps)
	}
	before, err := os.ReadFile(filepath.Join(root, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	storetest.Close(t, storetest.Open(t, root))
	after, err := os.ReadFile(filepath.Join(root, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("an open with nothing planned stamped the sidecar:\n%s\n->\n%s", before, after)
	}
}
