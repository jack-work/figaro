package cli

import (
	"strings"
	"testing"
)

func TestEveryActionHasASummaryAndASection(t *testing.T) {
	for _, a := range keyActions {
		if defaultDocs.actions[a.name] == nil {
			t.Errorf("action %s has no [action.%s] in keymap.toml", a.name, a.name)
		}
	}
	for name := range defaultDocs.actions {
		if actionByName[name] == nil {
			t.Errorf("[action.%s] documents no action", name)
		}
	}
}

func TestAnActionIsDescribedOnlyForModesItMeansSomethingIn(t *testing.T) {
	for name, d := range defaultDocs.actions {
		a := actionByName[name]
		if a == nil {
			continue
		}
		for mode := range d.in {
			if a.modes()&modeByName[mode] == 0 {
				t.Errorf("%s is described in %s, where it does nothing", name, mode)
			}
		}
	}
}

func TestEveryBoundActionShowsUpInTheHelpPanel(t *testing.T) {
	lead := map[string]string{}
	for _, d := range defaultDocs.actions {
		lead[d.name] = d.name
		for _, m := range d.with {
			lead[m] = d.name
		}
	}
	body := strings.Join(helpBody(modeTranscript, true), "\n")
	for i := range keymap {
		bd := &keymap[i]
		if actionByName[bd.action] == nil {
			continue
		}
		if helpRowFor(defaultDocs.actions[lead[bd.action]], modeTranscript, true) == "" {
			t.Errorf("%s (%s) has a binding and no row in the help panel", bd.action, bd.chord)
		}
	}
	if body == "" {
		t.Fatal("the help panel is empty")
	}
}

func TestTheShippedKeymapNamesOnlyKnownActionsAndModes(t *testing.T) {
	for _, l := range defaultLayers {
		for _, b := range l.binds {
			if strings.HasPrefix(b.action, prefixAction) {
				continue
			}
			if actionByName[b.action] == nil {
				t.Errorf("layer %s binds %q to the unknown action %q", l.name, b.keys, b.action)
			}
		}
	}
}

func TestParseKeymapRefusesWhatItCannotPlace(t *testing.T) {
	cases := map[string]string{
		"schema":      "schema = 2\n",
		"mode":        "schema = 1\n[[layer]]\nname = \"x\"\nmodes = [\"nowhere\"]\nbind = []\n",
		"no summary":  "schema = 1\n[action.down]\nsummary = \"\"\n",
		"in mode":     "schema = 1\n[[section]]\ntitle = \"s\"\nactions = [\"down\"]\n[action.down]\nsummary = \"x\"\nin.nowhere = \"y\"\n",
		"no section":  "schema = 1\n[action.down]\nsummary = \"x\"\n",
		"two places":  "schema = 1\n[[section]]\ntitle = \"s\"\nactions = [\"down\", \"down\"]\n[action.down]\nsummary = \"x\"\n",
		"unknown row": "schema = 1\n[[section]]\ntitle = \"s\"\nactions = [\"down\"]\n",
		"mode loop":   "schema = 1\n[mode-sets]\na = [\"b\"]\nb = [\"a\"]\n[[layer]]\nname = \"x\"\nmodes = [\"a\"]\nbind = []\n",
	}
	for name, doc := range cases {
		if _, err := parseKeymap([]byte(doc)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestParseKeymapResolvesModeSetsAndKeepsBindOrder(t *testing.T) {
	doc := "schema = 1\n[mode-sets]\nboth = [\"list\", \"visual\"]\n[[layer]]\nname = \"x\"\nmodes = [\"both\", \"composer\"]\nbind = [{ keys = \"b\", do = \"down\" }, { keys = \"a\", do = \"up\" }]\n"
	layers, err := parseKeymap([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	l := layers[0]
	if l.modes != inList|inVisual|inComposer {
		t.Errorf("modes = %b", l.modes)
	}
	if l.binds[0].keys != "b" || l.binds[1].keys != "a" {
		t.Errorf("binds = %+v", l.binds)
	}
}

func TestABindingNamesOneKey(t *testing.T) {
	diags := withUserKeys(t, binds("motions", "j Down", "down"))
	if len(diags) == 0 || !strings.Contains(diags[0].text, "one key per binding") {
		t.Fatalf("a two-key binding was not refused: %v", diags)
	}
	if _, diags := parseKeymapRefusal("schema = 1\n[[layer]]\nname = \"x\"\nmodes = [\"list\"]\nbind = [{ keys = \"j Down\", do = \"down\" }]\n"); len(diags) == 0 {
		t.Fatal("the shipped file accepted a two-key entry")
	}
}

func parseKeymapRefusal(doc string) ([]keyLayer, []compileDiag) {
	layers, err := parseKeymap([]byte(doc))
	if err != nil {
		return nil, []compileDiag{{text: err.Error()}}
	}
	_, diags := compileLayers(layers)
	return layers, diags
}
