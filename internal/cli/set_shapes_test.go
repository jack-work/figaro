package cli

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/outfit"
)

func TestASetSaysWhatDidNotLand(t *testing.T) {
	var f struct {
		DeletePaths []struct {
			Text  string   `json:"text"`
			Paths []string `json:"paths"`
		} `json:"delete_paths"`
		NotApplied []struct {
			Name  string                     `json:"name"`
			Form  map[string]json.RawMessage `json:"form"`
			Key   string                     `json:"key"`
			Value json.RawMessage            `json:"value"`
			Says  string                     `json:"says"`
		} `json:"not_applied"`
		Replaces []struct {
			Held  string `json:"held"`
			Value string `json:"value"`
		} `json:"replaces"`
	}
	raw, err := os.ReadFile("testdata/set_shapes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.DeletePaths {
		got, err := outfit.ParsePaths(c.Text)
		if err != nil || !slices.Equal(got, c.Paths) {
			t.Errorf("delete %q names %q (%v), want %q", c.Text, got, err, c.Paths)
		}
	}
	for _, c := range f.NotApplied {
		now := form.Snapshot{}.Apply(form.Build(form.Snapshot{}, c.Form, nil))
		if got := unmet(now, []form.Entry{{Key: c.Key, New: c.Value}}); got != c.Says {
			t.Errorf("%s: %q, want %q", c.Name, got, c.Says)
		}
	}
	for _, c := range f.Replaces {
		now := form.Snapshot{}.SetPath("q.claimed_by", json.RawMessage(c.Held))
		base := form.Snapshot{}.SetPath("q.claimed_by", json.RawMessage(c.Held))
		after := now.Apply(form.Build(base, map[string]json.RawMessage{"q.claimed_by": json.RawMessage(c.Value)}, nil))
		if got, _ := after.Get("q.claimed_by"); !form.NewValue(got).Equal(form.NewValue(json.RawMessage(c.Value))) {
			t.Errorf("%s over %s left %s", c.Value, c.Held, got)
		}
	}
}
