package cli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type keyBindJSON struct {
	Keys    string `json:"keys"`
	Action  string `json:"action"`
	Summary string `json:"summary,omitempty"`
	Source  string `json:"source"`
}

type keyLayerJSON struct {
	Name   string        `json:"name"`
	Modes  []string      `json:"modes"`
	Prefix bool          `json:"prefix,omitempty"`
	Binds  []keyBindJSON `json:"binds"`
}

type keyActionJSON struct {
	Name    string            `json:"name"`
	Modes   []string          `json:"modes"`
	Summary string            `json:"summary"`
	In      map[string]string `json:"in,omitempty"`
}

type keyEffectiveJSON struct {
	Mode string            `json:"mode"`
	Keys []keyEffectiveRow `json:"keys"`
}

type keyEffectiveRow struct {
	Keys    string `json:"keys"`
	Action  string `json:"action"`
	Layer   string `json:"layer"`
	Summary string `json:"summary,omitempty"`
}

func printJSON(v any) error {
	return json.NewEncoder(stdout).Encode(v)
}

func modeNamesOf(set keyModeSet) []string {
	var out []string
	for m := keyMode(0); m < numKeyModes; m++ {
		if set&(1<<m) != 0 {
			out = append(out, keymapModeName(m))
		}
	}
	return out
}

func bindSource(layer, keys, action string) string {
	for _, l := range defaultLayers {
		if l.name != layer {
			continue
		}
		for _, b := range l.binds {
			if b.keys == keys && b.action == action {
				return "default"
			}
		}
	}
	return "user"
}

func keyLayersJSON() []keyLayerJSON {
	out := make([]keyLayerJSON, 0, len(liveLayers))
	for _, l := range liveLayers {
		lj := keyLayerJSON{Name: l.name, Modes: modeNamesOf(l.modes), Prefix: l.prefix, Binds: []keyBindJSON{}}
		for _, b := range l.binds {
			lj.Binds = append(lj.Binds, keyBindJSON{Keys: b.keys, Action: b.action, Summary: actionSummary(b.action, 0, false), Source: bindSource(l.name, b.keys, b.action)})
		}
		out = append(out, lj)
	}
	return out
}

func keyActionsJSON() []keyActionJSON {
	out := make([]keyActionJSON, 0, len(keyActions))
	for _, a := range keyActions {
		out = append(out, keyActionJSON{Name: a.name, Modes: modeNamesOf(a.modes()), Summary: actionSummary(a.name, 0, false), In: defaultDocs.actions[a.name].in})
	}
	return out
}

func keymapModeName(m keyMode) string {
	if m == modeBox {
		return "command"
	}
	return modeName(m)
}

func modesByWord(word string) ([]keyMode, error) {
	for m := keyMode(0); m < numKeyModes; m++ {
		if keymapModeName(m) == word {
			return []keyMode{m}, nil
		}
	}
	if set, ok := modeNames[word]; ok {
		var out []keyMode
		for m := keyMode(0); m < numKeyModes; m++ {
			if set&(1<<m) != 0 {
				out = append(out, m)
			}
		}
		return out, nil
	}
	names := make([]string, 0, numKeyModes)
	for m := keyMode(0); m < numKeyModes; m++ {
		names = append(names, keymapModeName(m))
	}
	return nil, fmt.Errorf("no mode named %q (%s; or pit, pager, all)", word, strings.Join(names, ", "))
}

func effectiveRows(mode keyMode) []keyEffectiveRow {
	var rows []keyEffectiveRow
	seen := map[string]bool{}
	for i := range liveRows {
		bd := &liveRows[i]
		if bd.modes&(1<<mode) == 0 {
			continue
		}
		spelled := helpChordSpelling(bd)
		if seen[spelled] {
			continue
		}
		seen[spelled] = true
		rows = append(rows, keyEffectiveRow{Keys: spelled, Action: bd.action, Layer: bd.layer, Summary: actionSummary(bd.action, mode, true)})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Action < rows[j].Action })
	return rows
}

func keysEffective(args []string, asJSON bool) error {
	modes := []keyMode{}
	if len(args) > 0 {
		ms, err := modesByWord(args[0])
		if err != nil {
			return err
		}
		modes = ms
	} else {
		for m := keyMode(0); m < numKeyModes; m++ {
			modes = append(modes, m)
		}
	}
	var all []keyEffectiveJSON
	for _, m := range modes {
		all = append(all, keyEffectiveJSON{Mode: keymapModeName(m), Keys: effectiveRows(m)})
	}
	if asJSON {
		return printJSON(all)
	}
	for _, e := range all {
		fmt.Fprintf(stdout, "%s\n", e.Mode)
		w := 0
		for _, r := range e.Keys {
			w = max(w, len(r.Keys))
		}
		for _, r := range e.Keys {
			fmt.Fprintf(stdout, "  %-*s  %-22s %s\n", w, r.Keys, r.Action, r.Summary)
		}
	}
	return nil
}

type keyDescribeJSON struct {
	Key     string            `json:"key"`
	Mode    string            `json:"mode"`
	Layer   string            `json:"layer"`
	Action  string            `json:"action"`
	Summary string            `json:"summary,omitempty"`
	Then    []keyEffectiveRow `json:"then,omitempty"`
}

func keysDescribe(args []string, asJSON bool) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: keys describe <key> [<mode>]")
	}
	spec, err := parseKeySpec(args[0])
	if err != nil {
		return err
	}
	modes := []keyMode{}
	if len(args) > 1 {
		ms, err := modesByWord(args[1])
		if err != nil {
			return err
		}
		modes = ms
	} else {
		for m := keyMode(0); m < numKeyModes; m++ {
			modes = append(modes, m)
		}
	}
	var found []keyDescribeJSON
	for _, m := range modes {
		for i := range liveRows {
			bd := &liveRows[i]
			if bd.prefix != "" || bd.modes&(1<<m) == 0 || !chordIn(spec.chords, bd.chord) {
				continue
			}
			d := keyDescribeJSON{Key: args[0], Mode: keymapModeName(m), Layer: bd.layer, Action: bd.action, Summary: actionSummary(bd.action, m, true)}
			if name, ok := strings.CutPrefix(bd.action, prefixAction); ok {
				d.Then = prefixRowsIn(name, m)
			}
			found = append(found, d)
			break
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("%s is bound in no mode", args[0])
	}
	if asJSON {
		return printJSON(found)
	}
	for _, d := range found {
		fmt.Fprintf(stdout, "%s in %s: %s (layer %s)", d.Key, d.Mode, d.Action, d.Layer)
		if d.Summary != "" {
			fmt.Fprintf(stdout, ": %s", d.Summary)
		}
		fmt.Fprintln(stdout)
		for _, r := range d.Then {
			fmt.Fprintf(stdout, "    then %-6s %s: %s\n", r.Keys, r.Action, r.Summary)
		}
	}
	return nil
}

func chordIn(chords []chord, c chord) bool {
	for _, x := range chords {
		if x == c {
			return true
		}
	}
	return false
}

func prefixRowsIn(prefix string, mode keyMode) []keyEffectiveRow {
	var out []keyEffectiveRow
	for i := range liveRows {
		bd := &liveRows[i]
		if bd.prefix == prefix && bd.modes&(1<<mode) != 0 {
			out = append(out, keyEffectiveRow{Keys: bd.chord.spell(), Action: bd.action, Layer: bd.layer, Summary: actionSummary(bd.action, mode, true)})
		}
	}
	return out
}

func keyForAction(mode keyMode, action string) string {
	for i := range liveRows {
		bd := &liveRows[i]
		if bd.action != action || bd.modes&(1<<mode) == 0 || bd.prefix != "" {
			continue
		}
		if got := pagerIndex.lookup(mode, chordEvent(bd.chord)); got == nil || got.action != action {
			continue
		}
		return helpChordSpelling(bd)
	}
	return ""
}

func chordEvent(c chord) keyEvent {
	switch c.kind {
	case chordNav:
		return keyEvent{nav: c.nav}
	case chordCtrlLetter:
		return keyEvent{ctrl: c.b}
	case chordMeta:
		return keyEvent{meta: c.b}
	}
	return keyEvent{b: c.b}
}
