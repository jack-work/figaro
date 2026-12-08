package form

import (
	"slices"
	"testing"
)

func TestStudiesKeyedMovesEveryListShape(t *testing.T) {
	cases := []struct {
		name       string
		in         map[string]string
		want       map[string][]string
		notes      bool
		notesAgain bool
	}{
		{name: "a list of whole-form studies", in: map[string]string{StudiesKey: `["@a","@b"]`},
			want: map[string][]string{"@a": {"**"}, "@b": {"**"}}},
		{name: "a study with globs", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `["queue.**","brief"]`},
			want: map[string][]string{"@a": {"brief", "queue.**"}}},
		{name: "the legacy alias", in: map[string]string{"system.studies": `["@a"]`},
			want: map[string][]string{"@a": {"**"}}},
		{name: "already keyed", in: map[string]string{StudyPath("@a"): `true`, StudyGlobPath("@a", "queue.**"): `true`},
			want: map[string][]string{"@a": {"queue.**"}}},
		{name: "an unknown shape", in: map[string]string{StudiesKey: `7`},
			want: map[string][]string{}, notes: true, notesAgain: true},
		{name: "globs that all drop end the study rather than widen it", in: map[string]string{StudiesKey: `["@a","@b"]`, StudyKeysKey + ".@a": `["queue.$", "  "]`},
			want: map[string][]string{"@b": {"**"}}, notes: true},
		{name: "a member that is not one path segment ends and never widens another study", in: map[string]string{StudiesKey: `["@a","@a.secret"]`, StudyKeysKey + ".@a": `["brief"]`},
			want: map[string][]string{"@a": {"brief"}}, notes: true},
		{name: "a literal study_keys entry for a malformed member is removed", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey: `{"@a.secret":["x"],"@a":["brief"]}`},
			want: map[string][]string{"@a": {"brief"}}, notes: true},
		{name: "an empty keys object is no study, not a whole-form one", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `{}`},
			want: map[string][]string{}, notes: true},
		{name: "a keys object whose leaves are not true is no study", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `{"x":{"$":"yes"}}`},
			want: map[string][]string{}, notes: true},
		{name: "a '$' at the top of a keys object is no glob", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `{"$":true}`},
			want: map[string][]string{}, notes: true},
		{name: "a scalar study_keys root widens nothing", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey: `7`},
			want: map[string][]string{}, notes: true, notesAgain: true},
		{name: "a string study_keys value is its one glob", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `"queue.**"`},
			want: map[string][]string{"@a": {"queue.**"}}},
		{name: "any other scalar study_keys value ends the study", in: map[string]string{StudiesKey: `["@a"]`, StudyKeysKey + ".@a": `7`},
			want: map[string][]string{}, notes: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := migrationSnap(c.in)
			p, note := StudiesKeyed(s)
			got := s.Apply(p)
			if (note != "") != c.notes {
				t.Fatalf("note %q, want a note: %v", note, c.notes)
			}
			ids := Studies(got)
			if len(ids) != len(c.want) {
				t.Fatalf("studies %v, want %v", ids, c.want)
			}
			for id, globs := range c.want {
				if g := StudyGlobs(got, id); !slices.Equal(g, globs) {
					t.Fatalf("%s globs %v, want %v", id, g, globs)
				}
			}
			if again, note := StudiesKeyed(got); !again.IsIdentity() || (note != "") != c.notesAgain {
				t.Fatalf("a second run changed the form or its note: %q", note)
			}
		})
	}
}

func TestAStudyEntryWithNoGlobIsNoStudy(t *testing.T) {
	s := migrationSnap(map[string]string{StudyPath("@a"): `true`, StudyPath("@b"): `true`, StudyGlobPath("@b", "brief"): `true`})
	if got := Studies(s); !slices.Equal(got, []string{"@b"}) {
		t.Fatalf("studies = %v, want [@b]", got)
	}
}
