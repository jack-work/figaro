package form

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

func withinPatch(t *testing.T, raw string) Patch {
	t.Helper()
	var p Patch
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func withinEntries(p Patch) []string {
	var out []string
	for _, e := range p.Entries() {
		out = append(out, e.Key+" "+string(e.Old)+" -> "+string(e.New))
	}
	sort.Strings(out)
	return out
}

func TestWithinReadsTransitionsThroughEveryShapeOfWrite(t *testing.T) {
	cases := []struct {
		name  string
		patch string
		keys  []string
		want  []string
	}{
		{
			name:  "a scalar change at the path",
			patch: `{"object":{"Update":{"queue":{"object":{"Update":{"x":{"object":{"Update":{"state":{"scalar":{"Before":"posted","After":"claimed"}},"title":{"scalar":{"Before":"a","After":"b"}}}}}}}}}}}`,
			keys:  []string{"queue.x.state"},
			want:  []string{`queue.x.state "posted" -> "claimed"`},
		},
		{
			name:  "an ancestor delete, as the queue sweep writes it, ends the series at the path",
			patch: `{"object":{"Update":{"queue":{"object":{"Delete":{"x":{"state":"done","title":"t"},"y":{"state":"posted"}}}}}}}`,
			keys:  []string{"queue.x.state"},
			want:  []string{`queue.x.state "done" -> `},
		},
		{
			name:  "an ancestor set starts the series at the path",
			patch: `{"object":{"Update":{"queue":{"object":{"Set":{"x":{"state":"posted","title":"t"}}}}}}}`,
			keys:  []string{"queue.x.state"},
			want:  []string{`queue.x.state  -> "posted"`},
		},
		{
			name:  "a path matches every change under it",
			patch: `{"object":{"Update":{"queue":{"object":{"Update":{"x":{"object":{"Update":{"title":{"scalar":{"Before":"a","After":"b"}}}}}}}},"name":{"scalar":{"Before":"m","After":"n"}}}}}`,
			keys:  []string{"queue"},
			want:  []string{`queue.x.title "a" -> "b"`},
		},
		{
			name:  "a star segment takes every member and nothing beside the path",
			patch: `{"object":{"Update":{"queue":{"object":{"Set":{"y":{"state":"posted","title":"t"}},"Update":{"x":{"object":{"Update":{"state":{"scalar":{"Before":"posted","After":"done"}},"title":{"scalar":{"Before":"a","After":"b"}}}}}}}}}}}`,
			keys:  []string{"queue.*.state"},
			want:  []string{`queue.x.state "posted" -> "done"`, `queue.y.state  -> "posted"`},
		},
		{
			name:  "deleting the top key ends every member's series",
			patch: `{"object":{"Delete":{"queue":{"x":{"state":"done"},"y":{"state":"cancelled","title":"t"}}}}}`,
			keys:  []string{"queue.*.state"},
			want:  []string{`queue.x.state "done" -> `, `queue.y.state "cancelled" -> `},
		},
		{
			name:  "a scalar patch that replaced an object is cut at the path",
			patch: `{"object":{"Update":{"queue":{"scalar":{"Before":{"x":{"state":"posted"}},"After":{"x":{"state":"done"},"z":{"state":"posted"}}}}}}}`,
			keys:  []string{"queue.*.state"},
			want:  []string{`queue.x.state "posted" -> "done"`, `queue.z.state  -> "posted"`},
		},
		{
			name:  "keys are OR'd",
			patch: `{"object":{"Set":{"mantra":"m"},"Update":{"name":{"scalar":{"Before":"a","After":"b"}}}}}`,
			keys:  []string{"mantra", "name"},
			want:  []string{`mantra  -> "m"`, `name "a" -> "b"`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := withinPatch(t, c.patch).Within(c.keys)
			if !ok {
				t.Fatalf("no match, want %v", c.want)
			}
			if g := withinEntries(got); strings.Join(g, "\n") != strings.Join(c.want, "\n") {
				t.Fatalf("entries\n%s\nwant\n%s", strings.Join(g, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestWithinRefusesARecordThatTouchesNoPath(t *testing.T) {
	p := withinPatch(t, `{"object":{"Update":{"queue":{"object":{"Update":{"x":{"object":{"Update":{"title":{"scalar":{"Before":"a","After":"b"}}}}}}}}}}}`)
	if got, ok := p.Within([]string{"queue.x.state"}); ok {
		t.Fatalf("matched %v", withinEntries(got))
	}
	if _, ok := p.Within([]string{"queue.y"}); ok {
		t.Fatal("matched a sibling")
	}
}

func TestWithinKeepsAnAncestorSetApplicable(t *testing.T) {
	p := withinPatch(t, `{"object":{"Set":{"queue":{"x":{"state":"posted","title":"t"}}}}}`)
	got, ok := p.Within([]string{"queue.x.state"})
	if !ok {
		t.Fatal("no match")
	}
	after, err := got.Apply(NewValue(json.RawMessage(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	if string(after.Raw()) != `{"queue":{"x":{"state":"posted"}}}` {
		t.Fatalf("applied to {}: %s", after.Raw())
	}
	back, err := got.Inverse().Apply(after)
	if err != nil {
		t.Fatal(err)
	}
	if string(back.Raw()) != `{}` {
		t.Fatalf("inverse left %s", back.Raw())
	}
}
