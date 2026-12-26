package form

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestStudyKeysReadsBothShapesAStateHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		held string
		want []string
	}{
		{"the list an older state holds", `["queue.**","goal"]`, []string{"goal", "queue.**"}},
		{"the keyed tree", `{"queue":{"**":{"$":true}},"goal":{"$":true}}`, []string{"goal", "queue.**"}},
		{"the keyed tree of a whole study", `{"**":{"$":true}}`, nil},
		{"nothing held", `null`, nil},
		{"an empty list", `[]`, nil},
	} {
		snap := Snapshot{}.SetPath(StudyKeysKey+".@f", json.RawMessage(tc.held))
		if got := StudyKeys(snap, "@f"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
