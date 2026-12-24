package xwal

import (
	"os"
	"path/filepath"
	"testing"
)

// A store that has to read its tree again and cannot does not know who lives
// in it. An aborted import deletes the meta of whoever does not, so a tree
// that cannot be read must be an error and never a no.
func TestHoldsIsNoAnswerWhileTheTreeCannotBeRead(t *testing.T) {
	s, err := OpenStore(t.TempDir(), testStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Trunks.syncPendingBirths(); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(s.Trunks.root, s.Trunks.main)
	away := filepath.Join(t.TempDir(), "away")
	for _, step := range []struct {
		name  string
		move  [2]string
		holds bool
		fails bool
	}{
		{name: "it can be read", holds: true},
		{name: "it is gone", move: [2]string{tree, away}, fails: true},
		{name: "it is back", move: [2]string{away, tree}, holds: true},
	} {
		if step.move[0] != "" {
			if err := os.Rename(step.move[0], step.move[1]); err != nil {
				t.Fatal(err)
			}
		}
		s.Trunks.rootEpoch.Store(^uint64(0))
		holds, err := s.Trunks.Holds(tr)
		if holds != step.holds || (err != nil) != step.fails {
			t.Errorf("%s: Holds is %v, %v; want %v, an error: %v", step.name, holds, err, step.holds, step.fails)
		}
	}
	if holds, err := s.Trunks.Holds("nobody"); holds || err != nil {
		t.Errorf("Holds of a stranger is %v, %v", holds, err)
	}
}
