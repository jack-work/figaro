package cli

import (
	"strings"
	"testing"
)

func TestEveryHelpRowHasAKeymapFileName(t *testing.T) {
	named := map[helpID]bool{}
	for _, id := range helpByName {
		named[id] = true
	}
	for _, r := range helpRows {
		if !named[r.id] {
			t.Errorf("help row %d has no name for keymap.toml", r.id)
		}
	}
	if len(helpByName) != len(named) {
		t.Errorf("two help names share one row")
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
		"schema":    "schema = 2\n",
		"mode":      "schema = 1\n[[layer]]\nname = \"x\"\nmodes = [\"nowhere\"]\nbind = []\n",
		"help row":  "schema = 1\n[[layer]]\nname = \"x\"\nmodes = [\"list\"]\nbind = [{ keys = \"a\", do = \"down\", help = \"nope\" }]\n",
		"mode loop": "schema = 1\n[mode-sets]\na = [\"b\"]\nb = [\"a\"]\n[[layer]]\nname = \"x\"\nmodes = [\"a\"]\nbind = []\n",
	}
	for name, doc := range cases {
		if _, err := parseKeymap([]byte(doc)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestParseKeymapResolvesModeSetsAndKeepsBindOrder(t *testing.T) {
	doc := "schema = 1\n[mode-sets]\nboth = [\"list\", \"visual\"]\n[[layer]]\nname = \"x\"\nmodes = [\"both\", \"composer\"]\nbind = [{ keys = \"b\", do = \"down\" }, { keys = \"a\", do = \"up\", help = \"scroll\" }]\n"
	layers, err := parseKeymap([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	l := layers[0]
	if l.modes != inList|inVisual|inComposer {
		t.Errorf("modes = %b", l.modes)
	}
	if l.binds[0].keys != "b" || l.binds[1].keys != "a" || l.binds[1].help != helpScroll {
		t.Errorf("binds = %+v", l.binds)
	}
}
