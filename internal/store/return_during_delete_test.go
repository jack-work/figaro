package store

import (
	"sync"
	"testing"
)

// A delete decides from a scan that skipped a studier still buried by its
// move away; the studier comes back before the unlink. Either the delete sees
// the returned studier and keeps a husk, or the studier stops declaring the
// form: never a declaration of a form unlinked with no husk.
func TestAStudierReturningDuringADeleteNeverDeclaresAnUnlinkedForm(t *testing.T) {
	for _, stage := range []string{"marked", "decided"} {
		t.Run(stage, func(t *testing.T) {
			home, away := moveBackend(t), moveBackend(t)
			src, _, err := home.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
			if err != nil {
				t.Fatal(err)
			}
			w := newWatchers(t, home, 1)[0]
			if _, err := home.StudyForm(w, src, nil); err != nil {
				t.Fatal(err)
			}
			talk(t, home, w, 1, "alpha")
			moveWhole(t, home, away, w, "feedf00d")
			if _, err := home.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			home.removeStage = func(id, at string) {
				if id == src && at == stage {
					once.Do(func() { moveWhole(t, away, home, w, "beefcafe") })
				}
			}
			rmErr := home.Remove(src, false)
			home.removeStage = nil
			if rmErr != nil {
				t.Fatal(rmErr)
			}
			_, kept := home.store.trunks.Kind(src)
			snap, err := home.FormState(w)
			if err != nil {
				t.Fatal(err)
			}
			if !kept && len(studiesOf(snap)) > 0 {
				t.Fatalf("the returned studier declares %v, unlinked with no husk: its tail is lost and it is never told", studiesOf(snap))
			}
		})
	}
}
