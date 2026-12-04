package rpc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readCompatFixtures(t *testing.T) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob("testdata/compat/*/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no compat fixtures under testdata/compat (err %v): the guard checks nothing", err)
	}
	out := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = b
	}
	return out
}

func decodeFixture(t *testing.T, path string, b []byte) any {
	t.Helper()
	switch filepath.Base(path) {
	case "form_views.json":
		var v map[string]FormView
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s no longer decodes: %v", path, err)
		}
		return v
	}
	t.Fatalf("%s: no decoder registered for this fixture; add it to decodeFixture", path)
	return nil
}

func jsonSubset(want, got any, path string, miss *[]string) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			*miss = append(*miss, path)
			return
		}
		for k, wv := range w {
			gv, present := g[k]
			if !present {
				*miss = append(*miss, path+"."+k)
				continue
			}
			jsonSubset(wv, gv, path+"."+k, miss)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) < len(w) {
			*miss = append(*miss, path)
			return
		}
		for i := range w {
			jsonSubset(w[i], g[i], path+"[]", miss)
		}
	}
}

// A release's wire output must still decode into today's types and lose no
// field on the way back out: a rename or removal without a compat path drops
// the old name and fails here, naming it.
func TestAnOlderReleasesWireSurvivesTheCurrentTypes(t *testing.T) {
	for path, b := range readCompatFixtures(t) {
		t.Run(path, func(t *testing.T) {
			decoded := decodeFixture(t, path, b)
			again, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err := json.Unmarshal(b, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(again, &got); err != nil {
				t.Fatal(err)
			}
			var miss []string
			jsonSubset(want, got, "$", &miss)
			if len(miss) > 0 {
				t.Fatalf("%s: fields of the old wire are lost by the current types: %s\n"+
					"A renamed or removed wire field needs a compat path (decode the old name, and "+
					"declare it in WireLegacyNames) or a ProtocolVersion bump; see skills/figaro/reference/compatibility.md.",
					path, strings.Join(miss, ", "))
			}
		})
	}
}

func TestAV0100ViewDecodesItsRowActionsByName(t *testing.T) {
	b, err := os.ReadFile("testdata/compat/v0.100.0/form_views.json")
	if err != nil {
		t.Fatal(err)
	}
	var views map[string]FormView
	if err := json.Unmarshal(b, &views); err != nil {
		t.Fatal(err)
	}
	names := func(id string) []string {
		var out []string
		for _, a := range views[id].Actions {
			out = append(out, a.Action)
		}
		return out
	}
	if got, want := names("@arias"), []string{"activate", "delete"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("@arias actions = %v, want %v", got, want)
	}
	reaped := ""
	for id, v := range views {
		for _, a := range v.Actions {
			if a.Action == "delete-now" {
				reaped = id
			}
		}
	}
	if reaped == "" || !reflect.DeepEqual(names(reaped), []string{"restore", "delete-now"}) {
		t.Fatalf("the reaped view lost its actions: %v on %q", names(reaped), reaped)
	}
	for id, v := range views {
		for _, a := range v.Actions {
			if a.Action == "" {
				t.Fatalf("%s: action %q decoded with no action name", id, a.Label)
			}
		}
	}
}

// A 0.100.0 pager reads only the key; a current daemon keeps sending it for one minor.
func TestACurrentViewKeepsSendingTheOldKeyBesideTheAction(t *testing.T) {
	in := FormView{Actions: []ViewAction{
		{Action: "activate", Label: "attend", Local: ViewAttend},
		{Action: "delete", Label: "kill", Method: MethodKill},
		{Action: "restore", Label: "restore"},
		{Action: "delete-now", Label: "purge now"},
		{Action: "change-value", Label: "set"},
	}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Actions []map[string]any `json:"actions"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	want := []string{"Enter", "x", "r", "X", ""}
	for i, a := range raw.Actions {
		key, _ := a["key"].(string)
		if key != want[i] || a["action"] != in.Actions[i].Action {
			t.Fatalf("action %d on the wire = %v, want action %q and key %q", i, a, in.Actions[i].Action, want[i])
		}
	}
	var back FormView
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, in) {
		t.Fatalf("round trip changed the view: %+v vs %+v", back, in)
	}
}

func TestAnActionNamedBothWaysPrefersTheAction(t *testing.T) {
	var a ViewAction
	if err := json.Unmarshal([]byte(`{"action":"delete","key":"r","label":"kill"}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.Action != "delete" {
		t.Fatalf("action = %q, want the named action over the legacy key", a.Action)
	}
}
