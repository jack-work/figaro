package form_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func TestStudiesAreReadOnlyInTheShapeTheTransformLeaves(t *testing.T) {
	const keys = `{"@a":{"**":{"$":true}}}`
	for _, tc := range []struct {
		name   string
		state  map[string]string
		want   []string
		unread bool
	}{
		{name: "none"},
		{name: "a set with its keys", state: map[string]string{form.StudiesKey: `{"@a":true}`, form.StudyKeysKey: keys}, want: []string{"@a"}},
		{name: "a list", state: map[string]string{form.StudiesKey: `["@a"]`}, unread: true},
		{name: "a list at the old name", state: map[string]string{"system.studies": `["@a"]`}, unread: true},
		{name: "neither list nor set at the old name", state: map[string]string{"system.studies": `7`}, unread: true},
		{name: "a leftover at the old name beside a set", state: map[string]string{"system.studies": `["@b"]`, form.StudiesKey: `{"@a":true}`, form.StudyKeysKey: keys}, want: []string{"@a"}},
		{name: "a set without keys", state: map[string]string{form.StudiesKey: `{"@a":true}`}, unread: true},
		{name: "a set whose keys are a list", state: map[string]string{form.StudiesKey: `{"@a":true}`, form.StudyKeysKey: `{"@a":["brief"]}`}, unread: true},
		{name: "keys that are no object", state: map[string]string{form.StudiesKey: `{"@a":true}`, form.StudyKeysKey: `7`}, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := map[string]json.RawMessage{}
			for k, v := range tc.state {
				state[k] = json.RawMessage(v)
			}
			got, err := form.ReadStudies(form.FromMap(state))
			if errors.Is(err, form.ErrStudiesUnread) != tc.unread || !slices.Equal(got, tc.want) {
				t.Fatalf("read %v (%v), want %v unread %v", got, err, tc.want, tc.unread)
			}
		})
	}
}
