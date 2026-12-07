package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

func runKeysCaptured(t *testing.T, asJSON bool, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	old := stdout
	stdout = &out
	t.Cleanup(func() { stdout = old })
	err := runKeys(&config.Loaded{ConfigDir: t.TempDir()}, args, asJSON)
	return out.String(), err
}

func TestKeysJSONNamesEveryLayerAndMarksTheUsersBindings(t *testing.T) {
	withUserKeys(t, binds("user", "M-s", "sticky"))
	out, err := runKeysCaptured(t, true)
	if err != nil {
		t.Fatal(err)
	}
	var layers []keyLayerJSON
	if err := json.Unmarshal([]byte(out), &layers); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out)
	}
	if len(layers) != len(liveLayers) {
		t.Fatalf("%d layers in the JSON, %d live", len(layers), len(liveLayers))
	}
	var sources = map[string]string{}
	for _, l := range layers {
		for _, b := range l.Binds {
			sources[l.Name+" "+b.Keys] = b.Source
		}
	}
	if sources["user M-s"] != "user" || sources["motions j"] != "default" {
		t.Errorf("provenance wrong: user M-s=%q motions j=%q", sources["user M-s"], sources["motions j"])
	}
}

func TestKeysActionsJSONCarriesTheSummaries(t *testing.T) {
	out, err := runKeysCaptured(t, true, "actions")
	if err != nil {
		t.Fatal(err)
	}
	var actions []keyActionJSON
	if err := json.Unmarshal([]byte(out), &actions); err != nil {
		t.Fatal(err)
	}
	if len(actions) != len(keyActions) {
		t.Fatalf("%d actions in the JSON, %d registered", len(actions), len(keyActions))
	}
	for _, a := range actions {
		if a.Summary == "" {
			t.Errorf("%s has no summary", a.Name)
		}
	}
}

func TestKeysEffectiveIsWhatAKeyDoesAfterPrecedence(t *testing.T) {
	withUserKeys(t, binds("motions", "j", "", "J", "down"))
	out, err := runKeysCaptured(t, true, "effective", "list")
	if err != nil {
		t.Fatal(err)
	}
	var modes []keyEffectiveJSON
	if err := json.Unmarshal([]byte(out), &modes); err != nil || len(modes) != 1 || modes[0].Mode != "list" {
		t.Fatalf("effective list: %v\n%s", err, out)
	}
	byKey := map[string]string{}
	for _, r := range modes[0].Keys {
		byKey[r.Keys] = r.Action
	}
	if byKey["J"] != "down" {
		t.Errorf("J reaches %q in a list", byKey["J"])
	}
	if _, bound := byKey["j"]; bound {
		t.Errorf("j was unbound and still shows: %q", byKey["j"])
	}
}

func TestKeysDescribeNamesTheLayerTheActionAndWhatFollowsAPrefix(t *testing.T) {
	out, err := runKeysCaptured(t, false, "describe", "j", "transcript")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"j in transcript: down (layer motions)", "one line down"} {
		if !strings.Contains(out, want) {
			t.Errorf("describe j lacks %q:\n%s", want, out)
		}
	}
	out, err = runKeysCaptured(t, false, "describe", "z", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "then R") || !strings.Contains(out, "branch-open-all") {
		t.Errorf("describe z does not list what follows the prefix:\n%s", out)
	}
	if _, err := runKeysCaptured(t, false, "describe", "j", "nowhere"); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestKeysModesAreTheWordsKeysTomlUses(t *testing.T) {
	effective := func(word string) []string {
		t.Helper()
		out, err := runKeysCaptured(t, true, "effective", word)
		if err != nil {
			t.Fatalf("effective %s: %v", word, err)
		}
		var modes []keyEffectiveJSON
		if err := json.Unmarshal([]byte(out), &modes); err != nil {
			t.Fatalf("effective %s: %v\n%s", word, err, out)
		}
		var names []string
		for _, m := range modes {
			names = append(names, m.Mode)
		}
		return names
	}
	for _, word := range []string{"command", "panel"} {
		if got := effective(word); len(got) != 1 || got[0] != word {
			t.Errorf("effective %s printed modes %v", word, got)
		}
		if _, err := runKeysCaptured(t, false, "describe", "j", word); err != nil && strings.Contains(err.Error(), "no mode named") {
			t.Errorf("describe j %s: %v", word, err)
		}
	}
	if got := effective("pit"); strings.Join(got, ",") != "panel,list" && strings.Join(got, ",") != "list,panel" {
		t.Errorf("effective pit = %v, want the panel and list modes keymap.toml's pit set names", got)
	}
	if _, err := runKeysCaptured(t, true, "effective", "jump"); err == nil {
		t.Error("effective jump accepted a name keymap.toml does not use")
	}
	out, err := runKeysCaptured(t, true, "actions")
	if err != nil {
		t.Fatal(err)
	}
	var actions []keyActionJSON
	if err := json.Unmarshal([]byte(out), &actions); err != nil {
		t.Fatal(err)
	}
	for _, a := range actions {
		for _, m := range a.Modes {
			if m == "jump" {
				t.Errorf("%s lists mode jump, which keymap.toml calls command", a.Name)
			}
		}
	}
}
