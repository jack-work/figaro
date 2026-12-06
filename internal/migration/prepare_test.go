package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

func TestAPendingStoreIsMigratedOnACopyAndCommitted(t *testing.T) {
	for _, method := range []string{"", methodCopy} {
		t.Run("method="+method, func(t *testing.T) {
			state := t.TempDir()
			before := pendingStore(t, state)
			opt := options(state)
			opt.Method = method
			res := prepare(t, opt)
			if res.Record == nil || res.Record.Committed == 0 {
				t.Fatalf("no committed attempt: %+v", res.Record)
			}
			requireMigrated(t, state)
			prev := storetest.Print(t, filepath.Join(state, prevName))
			delete(prev, retiredName)
			if diff := diffPrint(before, prev); diff != "" {
				t.Fatalf("arias.prev is not the old store:\n%s", diff)
			}
			if again := prepare(t, opt); again.Record != nil {
				t.Fatal("a migrated store was copied again")
			}
		})
	}
}

func TestAFreshStoreIsNeitherWalkedNorCopied(t *testing.T) {
	state := t.TempDir()
	opt := options(state)
	opt.Hooks.At = func(p string) { t.Fatalf("a fresh store reached %s", p) }
	opt.Progress = func(stage string, _ int64) {
		if stage == "measuring" || stage == "copying" {
			t.Fatalf("a fresh store reached %s", stage)
		}
	}
	prepare(t, opt)
	if onDisk(t, filepath.Join(state, nextName)) || onDisk(t, filepath.Join(state, recordName)) {
		t.Fatal("a fresh store left an attempt behind")
	}
}

// The live store has a torn tail and .unclean, and a registered step appends
// through the copy's backend and then fails: arias is left as the old build
// wrote it, byte for byte, and the deterministic failure is recorded.
func TestFailedMigrationLeavesTheStoreAsTheOldBuildWroteIt(t *testing.T) {
	state := t.TempDir()
	live := filepath.Join(state, liveName)
	pendingStore(t, state)
	tearTail(t, live)
	writeFile(t, filepath.Join(live, ".unclean"), "open\n")
	before := storetest.Print(t, live)

	opt := options(state)
	appended := false
	opt.Hooks.AfterSteps = func(b *store.XwalBackend) error {
		for _, id := range b.Store().MatchID("", 10) {
			if _, err := b.ApplyForm(id, storetest.Set("brief", "written by a failing step")); err == nil {
				appended = true
			}
		}
		return errors.New("the step found a shape it cannot convert")
	}
	_, err := Prepare(context.Background(), opt)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Kind != KindStep || !strings.Contains(err.Error(), "rm "+filepath.Join(state, refusedName)) {
		t.Fatalf("Prepare = %v, want a step refusal naming the rm that clears it", err)
	}
	if !appended {
		t.Fatal("the failing step wrote nothing; the test proves nothing")
	}
	requireOld(t, state, before)
	if g := generation(t, live); g != 2 {
		t.Fatalf("the sidecar says generation %d after a failed migration", g)
	}
	r, _ := readRefused(filepath.Join(state, refusedName))
	if r == nil || r.Kind != KindStep || r.Revision != "rev-a" {
		t.Fatalf("refused.json = %+v", r)
	}
}

func tearTail(t testing.TB, live string) {
	t.Helper()
	segs, _ := filepath.Glob(filepath.Join(live, "ir", "*", "*.jsonl"))
	if len(segs) == 0 {
		t.Fatal("no IR segment to tear")
	}
	f, err := os.OpenFile(segs[len(segs)-1], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"torn":`); err != nil {
		t.Fatal(err)
	}
}

func TestSameRevisionRefusesWithoutCopying(t *testing.T) {
	state := t.TempDir()
	before := pendingStore(t, state)
	opt := options(state)
	opt.Hooks.AfterSteps = func(*store.XwalBackend) error { return errors.New("deterministic") }
	if _, err := Prepare(context.Background(), opt); err == nil {
		t.Fatal("the failing step passed")
	}

	again := options(state)
	again.Hooks.At = func(p string) { t.Fatalf("a refused revision reached %s", p) }
	again.Progress = func(stage string, _ int64) {
		if stage == "measuring" {
			t.Fatal("a refused revision walked the store")
		}
	}
	_, err := Prepare(context.Background(), again)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Kind != KindStep {
		t.Fatalf("second start = %v, want the recorded refusal", err)
	}
	requireOld(t, state, before)

	other := options(state)
	other.Revision = "rev-b"
	prepare(t, other)
	requireMigrated(t, state)
	if onDisk(t, filepath.Join(state, refusedName)) {
		t.Fatal("refused.json outlived the build that fixed it")
	}
}

func TestAnIOErrorIsNotRecorded(t *testing.T) {
	state := t.TempDir()
	pendingStore(t, state)
	opt := options(state)
	opt.Hooks.AfterSteps = func(*store.XwalBackend) error {
		return &os.PathError{Op: "write", Path: "x", Err: syscall.EIO}
	}
	_, err := Prepare(context.Background(), opt)
	if err == nil || errors.As(err, new(*Refusal)) {
		t.Fatalf("an EIO became %v, want a plain retryable error", err)
	}
	if onDisk(t, filepath.Join(state, refusedName)) {
		t.Fatal("an I/O error was recorded as a refusal")
	}
}

func TestACanceledStepIsNotRecorded(t *testing.T) {
	state := t.TempDir()
	before := pendingStore(t, state)
	ctx, cancel := context.WithCancel(context.Background())
	opt := options(state)
	opt.Hooks.At = func(p string) {
		if p == "copy-file" {
			cancel()
		}
	}
	_, err := Prepare(ctx, opt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare = %v, want the cancellation", err)
	}
	if onDisk(t, filepath.Join(state, refusedName)) {
		t.Fatal("a SIGTERM was recorded as a refusal")
	}
	if err := recoverAttempt(dirs{state}, nil, func(string) {}, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	requireOld(t, state, before)
	prepare(t, options(state))
	requireMigrated(t, state)
}

func TestPreflightRefusesShortDisk(t *testing.T) {
	state := t.TempDir()
	before := pendingStore(t, state)
	writeFile(t, filepath.Join(state, prevName, "kept"), "x")
	free := int64(1 << 20)
	opt := options(state)
	opt.Method = methodCopy
	opt.Free = func(string) (int64, error) { return free, nil }
	_, err := Prepare(context.Background(), opt)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Kind != KindSpace || !strings.Contains(err.Error(), prevName) {
		t.Fatalf("Prepare = %v, want a space refusal that offers arias.prev", err)
	}
	requireOld(t, state, before)
	r, _ := readRefused(filepath.Join(state, refusedName))
	if r == nil || r.Kind != KindSpace || r.Need <= free {
		t.Fatalf("refused.json = %+v", r)
	}

	opt.Progress = func(stage string, _ int64) {
		if stage == "measuring" {
			t.Fatal("a start still short of space walked the store")
		}
	}
	if _, err := Prepare(context.Background(), opt); !errors.As(err, &ref) || ref.Kind != KindSpace {
		t.Fatalf("second start = %v", err)
	}

	free = r.Need
	opt.Progress = nil
	prepare(t, opt)
	requireMigrated(t, state)
}

func TestARepairRunsBeforeTheCopyOpens(t *testing.T) {
	state := t.TempDir()
	live := filepath.Join(state, liveName)
	alt := storetest.StampedOwnLog(t, live)
	storetest.Generation(t, live, 2)
	prepare(t, options(state))
	requireMigrated(t, state)
	b := storetest.Open(t, live)
	defer storetest.Close(t, b)
	if _, err := b.FormState(alt); err != nil {
		t.Fatalf("the fork's form after the migration: %v", err)
	}
}

func TestAnUncleanStoreStillReconcilesAfterAMigration(t *testing.T) {
	state := t.TempDir()
	live := filepath.Join(state, liveName)
	pendingStore(t, state)
	writeFile(t, filepath.Join(live, ".unclean"), "open\n")
	res := prepare(t, options(state))
	if !res.Unclean {
		t.Fatal("the copy's open did not see the crash")
	}
	b := storetest.Open(t, live)
	defer storetest.Close(t, b)
	if !b.RefsNeedMigration() {
		t.Fatal("after a migration from an unclean store the backref rebuild does not run")
	}
}

func TestAStoreFromTheFutureIsRefusedUntouched(t *testing.T) {
	state := t.TempDir()
	live := filepath.Join(state, liveName)
	storetest.Conversation(t, live, 1)
	storetest.Generation(t, live, 99)
	before := storetest.Print(t, live)
	_, err := Prepare(context.Background(), options(state))
	var ref *Refusal
	if !errors.As(err, &ref) || !errors.Is(err, store.ErrFutureStore) || strings.Contains(err.Error(), "previous figaro") {
		t.Fatalf("Prepare = %v, want a refusal that sends the store forward, not back", err)
	}
	requireOld(t, state, before)
}

func TestARecordFromTheFutureIsRefusedUntouched(t *testing.T) {
	state := t.TempDir()
	before := pendingStore(t, state)
	writeFile(t, filepath.Join(state, recordName), `{"v": 2, "id": "x"}`)
	writeFile(t, filepath.Join(state, nextName, "f"), "x")
	_, err := Prepare(context.Background(), options(state))
	if !errors.Is(err, ErrFutureRecord) {
		t.Fatalf("Prepare = %v", err)
	}
	if !onDisk(t, filepath.Join(state, nextName, "f")) || !onDisk(t, filepath.Join(state, recordName)) {
		t.Fatal("a future record's attempt was touched")
	}
	if after := storetest.Print(t, filepath.Join(state, liveName)); diffPrint(before, after) != "" {
		t.Fatal("a future record's store was touched")
	}
}

func TestStraysWithoutARecordAreRemoved(t *testing.T) {
	state := t.TempDir()
	pendingStore(t, state)
	writeFile(t, filepath.Join(state, nextName, "x", "f"), "x")
	writeFile(t, filepath.Join(state, swapName, "f"), "x")
	if err := recoverAttempt(dirs{state}, nil, func(string) {}, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if onDisk(t, filepath.Join(state, nextName)) || onDisk(t, filepath.Join(state, swapName)) {
		t.Fatal("a stray copy survived recovery")
	}
}

func TestALoneCopyWithoutARecordIsNotTakenForTheStore(t *testing.T) {
	state := t.TempDir()
	writeFile(t, filepath.Join(state, nextName, "xwal.json"), "{}")
	err := recoverAttempt(dirs{state}, nil, func(string) {}, func(int64) {})
	if err == nil || !onDisk(t, filepath.Join(state, nextName, "xwal.json")) {
		t.Fatalf("recovery = %v; a lone arias.next was removed or adopted", err)
	}
}

func TestAHalfWrittenRecordIsSwept(t *testing.T) {
	state := t.TempDir()
	pendingStore(t, state)
	writeFile(t, filepath.Join(state, recordName+".tmp"), `{"v":1,`)
	prepare(t, options(state))
	if onDisk(t, filepath.Join(state, recordName+".tmp")) {
		t.Fatal("a half-written record outlived the next start")
	}
}
