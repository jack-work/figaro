package migration

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestPrevIsKeptFourteenDaysThenRemoved(t *testing.T) {
	state := t.TempDir()
	d := dirs{state}
	t0 := time.UnixMilli(1_765_000_000_000)
	writeFile(t, filepath.Join(d.prev(), "old"), "x")
	writeFile(t, filepath.Join(d.prev(), retiredName), strconv.FormatInt(t0.UnixMilli(), 10)+"\n")

	if err := Prune(context.Background(), state, t0.Add(KeepPrev-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !onDisk(t, filepath.Join(d.prev(), "old")) {
		t.Fatal("arias.prev went before its fourteen days")
	}
	if err := Prune(context.Background(), state, t0.Add(KeepPrev+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if onDisk(t, d.prev()) {
		t.Fatal("arias.prev outlived its fourteen days")
	}
	if drops, _ := filepath.Glob(filepath.Join(state, dropPrefix+"*")); len(drops) != 0 {
		t.Fatalf("retired stores left behind: %v", drops)
	}
}

// A rename does not touch a directory's mtime, so only the stamp dates a
// prev (N8b); one without a stamp starts its clock now instead of going.
func TestAnUnstampedPrevStartsItsClockAndStays(t *testing.T) {
	state := t.TempDir()
	d := dirs{state}
	writeFile(t, filepath.Join(d.prev(), "old"), "x")
	now := time.UnixMilli(1_765_000_000_000)
	if err := Prune(context.Background(), state, now); err != nil {
		t.Fatal(err)
	}
	at, ok := retiredAt(d.prev())
	if !ok || !at.Equal(now) || !onDisk(t, filepath.Join(d.prev(), "old")) {
		t.Fatalf("unstamped prev: stamp %v (%v), kept %v", at, ok, onDisk(t, filepath.Join(d.prev(), "old")))
	}
}

func TestRetiredStoresAreRemovedAfterReady(t *testing.T) {
	state := t.TempDir()
	writeFile(t, filepath.Join(state, dropPrefix+"1", "a", "b"), "x")
	writeFile(t, filepath.Join(state, dropPrefix+"2", "c"), "x")
	writeFile(t, filepath.Join(state, liveName, "kept"), "x")
	if err := Prune(context.Background(), state, time.Now()); err != nil {
		t.Fatal(err)
	}
	if drops, _ := filepath.Glob(filepath.Join(state, dropPrefix+"*")); len(drops) != 0 {
		t.Fatalf("retired stores left behind: %v", drops)
	}
	if !onDisk(t, filepath.Join(state, liveName, "kept")) {
		t.Fatal("the pruner touched arias")
	}
}

func TestACanceledPruneStops(t *testing.T) {
	state := t.TempDir()
	for i := range 50 {
		writeFile(t, filepath.Join(state, dropPrefix+"1", strconv.Itoa(i)), "x")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Prune(ctx, state, time.Now()); err == nil {
		t.Fatal("a canceled prune ran to the end")
	}
}

func TestTheStampOfAnEarlierUpgradeIsNotCarriedIntoTheNextPrev(t *testing.T) {
	state := t.TempDir()
	d := dirs{state}
	first, now := time.UnixMilli(1_765_000_000_000), time.UnixMilli(1_769_000_000_000)
	writeFile(t, filepath.Join(d.live(), "new"), "x")
	writeFile(t, filepath.Join(d.next(), "old"), "x")
	writeFile(t, filepath.Join(d.next(), retiredName), strconv.FormatInt(first.UnixMilli(), 10)+"\n")
	if err := finish(d, &Record{Committed: 1}, func() time.Time { return now }, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if at, ok := retiredAt(d.prev()); !ok || !at.Equal(now) {
		t.Fatalf("arias.prev counts from %v (%v), want %v", at, ok, now)
	}
}
