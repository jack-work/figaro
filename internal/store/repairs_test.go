package store_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

func recordedRepairs(t *testing.T, root string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Repairs []string `json:"repairs"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Repairs
}

func requireStampedShape(t *testing.T, root, alt string) {
	t.Helper()
	b := storetest.Open(t, root)
	defer storetest.Close(t, b)
	if _, err := b.FormState(alt); !errors.Is(err, xwal.ErrAbsorbConflict) {
		t.Fatalf("the fork's form reads (err %v); the test does not build the refusing shape", err)
	}
}

func TestAStampedOwnLogIsRepairedOnceAndRecorded(t *testing.T) {
	root := t.TempDir()
	alt := storetest.StampedOwnLog(t, root)
	requireStampedShape(t, root, alt)

	reps, err := store.RunRepairs(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 || reps[0].Name != "stamped-own-logs" || reps[0].Fixed != 1 {
		t.Fatalf("repairs = %+v, want stamped-own-logs fixing one channel", reps)
	}
	if got := recordedRepairs(t, root); !slices.Equal(got, []string{"stamped-own-logs"}) {
		t.Fatalf("sidecar repairs = %v", got)
	}
	b := storetest.Open(t, root)
	if snap, err := b.FormState(alt); err != nil || !snap.Has("brief") {
		t.Fatalf("after the repair the fork's form reads %v (err %v)", snap, err)
	}
	storetest.Close(t, b)

	if again, err := store.RunRepairs(root, nil); err != nil || len(again) != 0 {
		t.Fatalf("a recorded repair ran again: %+v (err %v)", again, err)
	}
}

func TestRepairRerunsWhenAnOlderBuildErasedTheRecord(t *testing.T) {
	root := t.TempDir()
	storetest.StampedOwnLog(t, root)
	if _, err := store.RunRepairs(root, nil); err != nil {
		t.Fatal(err)
	}
	storetest.DropSidecarFields(t, root, "repairs")
	reps, err := store.RunRepairs(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 || reps[0].Fixed != 0 {
		t.Fatalf("after an older build's open the repair ran %+v, want once with nothing left to fix", reps)
	}
	if got := recordedRepairs(t, root); !slices.Equal(got, []string{"stamped-own-logs"}) {
		t.Fatalf("sidecar repairs = %v", got)
	}
}

func TestAFreshDirectoryGetsNoRepairRecord(t *testing.T) {
	root := t.TempDir()
	if reps, err := store.RunRepairs(root, nil); err != nil || len(reps) != 0 {
		t.Fatalf("repairs on an empty directory: %+v (err %v)", reps, err)
	}
	if _, err := os.Stat(filepath.Join(root, "schema.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a fresh directory got a sidecar (err %v)", err)
	}
}

// The fingerprint a build publishes (and the store golden its release
// records) must name exactly the repairs its start runs and records.
func TestTheFingerprintNamesTheRepairsAStartRecords(t *testing.T) {
	root := t.TempDir()
	storetest.StampedOwnLog(t, root)
	storetest.DropSidecarFields(t, root, "repairs")
	if _, err := store.RunRepairs(root, nil); err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(slices.Values(recordedRepairs(t, root)))
	if want := store.Fingerprint().Repairs; !slices.Equal(got, want) {
		t.Fatalf("a start records repairs %v, the fingerprint names %v", got, want)
	}
}
