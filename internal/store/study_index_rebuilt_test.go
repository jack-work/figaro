package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func damageStudierSet(t *testing.T, be *XwalBackend, src string) {
	t.Helper()
	be.dropForm(src)
	file := &presentFile{path: be.presentPath(src)}
	if err := os.MkdirAll(filepath.Dir(file.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file.path, []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file.logPath()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// Until its set is rebuilt a source reads as studied by somebody unknown: its
// husk is never collected and its history never trimmed.
func TestAReconcileThatPutEveryDeclaredStudierMakesALostSetReadAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared bool
		blind    bool
		broken   bool
		wantRead bool
	}{
		{name: "nobody declares it", wantRead: true},
		{name: "a declared studier is put back", declared: true, wantRead: true},
		{name: "a bound form that cannot be read may declare it", declared: true, blind: true},
		{name: "a declared studier could not be put back", declared: true, broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			be, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
			if err != nil {
				t.Fatal(err)
			}
			ws := newWatchers(t, be, 2)
			if tc.declared {
				if _, err := be.StudyForm(ws[0], src, nil); err != nil {
					t.Fatal(err)
				}
			}
			if tc.blind {
				corruptBoundForm(t, dir, be, ws[1])
			} else {
				be.Close()
			}
			if be, err = NewXwalBackend(dir, 0); err != nil {
				t.Fatal(err)
			}
			damageStudierSet(t, be, src)
			if tc.broken {
				be.wrapPresent = func(p *presentFile) PresentStore { return brokenDisk{p} }
			}
			if _, err := be.StudyIndexOf(src); !errors.Is(err, ErrStudyIndexUnreadable) {
				t.Fatalf("the damaged set reads: %v", err)
			}
			be.ReconcileStudyIndex()
			be.wrapPresent = nil
			be.Close()
			again, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			ix, err := again.StudyIndexOf(src)
			if !tc.wantRead {
				if !errors.Is(err, ErrStudyIndexUnreadable) {
					t.Fatalf("a set that may lack a studier reads as whole: %+v %v", ix, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the rebuilt set still does not read: %v", err)
			}
			if _, held := ix.Studiers[bare(ws[0])]; held != tc.declared || len(ix.Studiers) > 1 {
				t.Fatalf("the rebuilt set holds %+v, want the declared studier %v", ix.Studiers, tc.declared)
			}
			again.ReconcileStudyIndex()
			if err := again.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			if again.IsHusk(src) != tc.declared {
				t.Fatalf("after the rebuild a delete kept a husk: %v, want %v", again.IsHusk(src), tc.declared)
			}
		})
	}
}

// A move counts the entries that a lost set still shows, so it has to tell
// the same ones, or it is refused at every settle.
func TestAMoveTellsTheStudiersALostSetStillShows(t *testing.T) {
	b := moveBackend(t)
	a, _, w := movingPair(t, b)
	c, token := exportedForMove(t, b, a)
	if _, err := b.DropForm(w, a); err != nil {
		t.Fatal(err)
	}
	damageStudierSet(t, b, a)
	if err := b.putStudyEntry(a, w, StudyEntry{From: 1, Dropped: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.StudyIndexOf(a); !errors.Is(err, ErrStudyIndexUnreadable) {
		t.Fatalf("the damaged set reads: %v", err)
	}
	if err := b.RemoveMoved(c, token, b.StudiersOfEach(c.TrunkIDs())); err != nil {
		t.Fatalf("the move of a form with a lost set is refused: %v", err)
	}
}
