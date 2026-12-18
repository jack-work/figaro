package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestARecursiveDeleteOfAStudiedFormKeepsItsHusk(t *testing.T) {
	be, src, _, delivered := studiedUnboundForm(t)
	if _, _, err := be.CreateForm(src, setPatch(map[string]string{"child": "of the studied form"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, true); err != nil {
		t.Fatal(err)
	}
	requireOwed(t, be, src, delivered)
}

func TestARecursiveDeleteKeepsAStudiedChildsHusk(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	parent, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "parent"}))
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := be.CreateForm(parent, setPatch(map[string]string{"brief": "studied child"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, child, nil); err != nil {
		t.Fatal(err)
	}
	at, _ := be.FormAt(child)
	if _, err := be.ApplyForm(child, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(parent, true); err != nil {
		t.Fatal(err)
	}
	requireOwed(t, be, child, at.Version)
}

func studiedBoardWithoutIndex(t *testing.T, damage func(path string)) (*XwalBackend, string, uint64) {
	t.Helper()
	checkpointEvery(t, 0, 5)
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	id := newBoardForm(t, b)
	patchBoard(t, b, id, 0, 50)
	w := newWatchers(t, b, 1)[0]
	if _, err := b.StudyForm(w, id, nil); err != nil {
		t.Fatal(err)
	}
	start, _ := startOf(b, id, w)
	patchBoard(t, b, id, 50, 400)
	settleCheckpoints(t, b, id)
	path := b.presentPath(id)
	b.Close()
	folded := &presentFile{path: path}
	if snap, v, err := folded.Load(); err != nil || folded.Reset(snap, v) != nil {
		t.Fatalf("the present log could not be folded for the fixture: %v", err)
	}
	damage(path)
	again, err := NewXwalBackend(dir, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	return again, id, start
}

func TestRetentionBeforeTheFirstReconcileKeepsAStudiersHistory(t *testing.T) {
	b, id, start := studiedBoardWithoutIndex(t, func(path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	f := retainAndReopen(t, b, id)
	if _, err := f.StateAt(start); err != nil {
		t.Fatalf("doctor gc before the first sweep dropped the studier's start %d: %v", start, err)
	}
}

func TestAnUnreadableIndexDoesNotReadAsNoStudiers(t *testing.T) {
	b, id, start := studiedBoardWithoutIndex(t, func(path string) {
		if err := os.WriteFile(path, []byte("{\"from\": "), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f := retainAndReopen(t, b, id)
	if _, err := f.StateAt(start); err != nil {
		t.Fatalf("a torn index file let retention drop the studier's start %d: %v", start, err)
	}
}

func TestAReconciledStudierDoesNotPinTheWholeHistory(t *testing.T) {
	b, id, start := studiedBoardWithoutIndex(t, func(path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	b.ReconcileStudyIndex()
	ix, err := b.StudyIndexOf(id)
	if err != nil {
		t.Fatal(err)
	}
	for w, e := range ix.Studiers {
		if from := e.From; from == 0 {
			t.Fatalf("reconcile gave studier %s a floor of 0, which pins all history forever (its start was %d)", w, start)
		}
	}
}

func TestAStudierWhoseStartIsZeroKeepsTheWholeHistory(t *testing.T) {
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	setHistory(t, b, id, "studied")
	patchBoard(t, b, id, 0, 400)
	settleCheckpoints(t, b, id)
	w := newWatchers(t, b, 1)[0]
	if _, err := b.StudyForm(w, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.putStudyEntry(id, w, StudyEntry{From: 0}); err != nil {
		t.Fatal(err)
	}
	f := retainAndReopen(t, b, id)
	if floor := f.PatchFloor(); floor > 1 {
		t.Fatalf("a studier owed everything from 0 lost the records below %d", floor)
	}
}

func TestAnIndexThatCannotBeRebuiltKeepsTheHistory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode")
	}
	b, id, start := studiedBoardWithoutIndex(t, func(path string) {
		if err := os.WriteFile(path, []byte("{\"from\": "), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Dir(path), 0o700) })
	})
	f := retainAndReopen(t, b, id)
	if _, err := f.StateAt(start); err != nil {
		t.Fatalf("an index the sweep could not rebuild let retention drop the studier's start %d: %v", start, err)
	}
}
