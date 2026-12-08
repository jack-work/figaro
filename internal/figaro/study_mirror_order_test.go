package figaro

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

// The mirror follows durable order: a declaration read at an older version that
// arrives after a newer one (its write stalled) is dropped, not applied.
func TestAnOlderStudyReadArrivingLateLeavesTheMirrorAsTheNewerOneSetIt(t *testing.T) {
	a := &Agent{id: "mirror", form: &form.State{}}
	declared := func(ids ...string) map[string]json.RawMessage {
		set := map[string]json.RawMessage{}
		keys := map[string]any{}
		for _, id := range ids {
			set[id] = json.RawMessage("true")
			keys[id] = map[string]any{form.WholeFormGlob: map[string]bool{"$": true}}
		}
		raw, _ := json.Marshal(set)
		globs, _ := json.Marshal(keys)
		return map[string]json.RawMessage{form.StudiesKey: raw, form.StudyKeysKey: globs}
	}
	a.publishStudies(store.StudyDecl{Studies: []string{"@a", "@b"}, Version: 7, Changed: true, Declared: declared("@a", "@b")})
	a.publishStudies(store.StudyDecl{Studies: []string{"@a"}, Version: 5, Changed: true, Declared: declared("@a")})
	if got := form.Studies(a.form.Snapshot()); !slices.Equal(got, []string{"@a", "@b"}) {
		t.Fatalf("mirror studies = %v after a late older read, want [@a @b]", got)
	}
	a.publishStudies(store.StudyDecl{Studies: []string{"@a", "@b"}, Version: 7, Changed: true, Declared: declared("@a")})
	if got := form.Studies(a.form.Snapshot()); !slices.Equal(got, []string{"@a", "@b"}) {
		t.Fatalf("mirror studies = %v after a repeat of the same version, want it ignored", got)
	}
	a.publishStudies(store.StudyDecl{Studies: []string{"@b"}, Version: 9, Changed: true, Declared: declared("@b")})
	if got := form.Studies(a.form.Snapshot()); !slices.Equal(got, []string{"@b"}) {
		t.Fatalf("mirror studies = %v after a newer read, want [@b]", got)
	}
}
