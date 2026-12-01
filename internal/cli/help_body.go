package cli

import (
	"strings"

	"github.com/mattn/go-runewidth"
)

const helpKeyColumn = 22

func helpBody(from keyMode, all bool) []string {
	var rows []string
	for _, sec := range defaultDocs.sections {
		if sec.hidden {
			continue
		}
		var lines []string
		for _, name := range sec.actions {
			if line := helpRowFor(defaultDocs.actions[name], from, all); line != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			continue
		}
		rows = append(rows, "  "+sec.title)
		rows = append(rows, lines...)
	}
	if bound := helpBoundCommands(from, all); len(bound) > 0 {
		rows = append(rows, "  Commands you bound")
		rows = append(rows, bound...)
	}
	if line := helpAllHint(all); line != "" {
		rows = append(rows, "  "+line)
	}
	if line := helpDiagLine(); line != "" {
		rows = append(rows, "  "+line)
	}
	return rows
}

func helpRowFor(d *actionDoc, from keyMode, all bool) string {
	parts := append([]string{d.name}, d.with...)
	var keys, texts []string
	complete := true
	for _, name := range parts {
		spelled := helpKeysFor(name, from, all)
		if spelled == "" {
			complete = false
			continue
		}
		keys = append(keys, spelled)
		texts = append(texts, helpTextFor(defaultDocs.actions[name], from, all))
	}
	if len(keys) == 0 {
		return ""
	}
	text := strings.Join(texts, " / ")
	if d.row != "" && complete {
		text = d.row
	}
	return helpLine(strings.Join(keys, " · "), text)
}

func helpLine(keys, text string) string {
	pad := helpKeyColumn - runewidth.StringWidth(keys)
	if pad < 1 {
		pad = 1
	}
	return "    " + keys + strings.Repeat(" ", pad) + text
}

func helpTextFor(d *actionDoc, from keyMode, all bool) string {
	if !all {
		if text, ok := d.in[modeName(from)]; ok {
			return text
		}
	}
	return d.summary
}

func helpKeysFor(action string, from keyMode, all bool) string {
	var spelled []string
	confined := map[string]keyModeSet{}
	for i := range liveRows {
		bd := &liveRows[i]
		if bd.action != action || bd.modes == 0 {
			continue
		}
		if !all && bd.modes&(1<<from) == 0 {
			continue
		}
		s := helpChordSpelling(bd)
		if _, seen := confined[s]; !seen {
			spelled = append(spelled, s)
		}
		confined[s] |= bd.modes
	}
	if len(spelled) == 0 {
		return ""
	}
	if all {
		for i, s := range spelled {
			spelled[i] = helpModeQualifier(confined[s]) + s
		}
	}
	return strings.Join(spelled, "/")
}

func helpChordSpelling(bd *keyBinding) string {
	if bd.prefix == "" {
		return bd.chord.spell()
	}
	for i := range liveRows {
		arm := &liveRows[i]
		if arm.action == prefixAction+bd.prefix && arm.modes&bd.modes != 0 {
			first, second := arm.chord.spell(), bd.chord.spell()
			if len(first) == 1 && len(second) == 1 {
				return first + second
			}
			return first + " " + second
		}
	}
	return bd.chord.spell()
}

func helpBoundCommands(from keyMode, all bool) []string {
	var out []string
	seen := map[string]bool{}
	for i := range liveRows {
		bd := &liveRows[i]
		line, ok := boundCommand(bd.action)
		if !ok || bd.modes == 0 || (!all && bd.modes&(1<<from) == 0) {
			continue
		}
		s := helpChordSpelling(bd)
		if seen[s+bd.action] {
			continue
		}
		seen[s+bd.action] = true
		out = append(out, helpLine(s, ":"+line))
	}
	return out
}

func helpAllHint(all bool) string {
	keys := helpKeysFor("help-all", modeList, true)
	if keys == "" {
		return ""
	}
	keys = strings.TrimPrefix(keys, "(in a list) ")
	if all {
		return keys + " shows only the keys of the mode you came from"
	}
	return keys + " shows every key"
}

func actionSummary(action string, mode keyMode, inMode bool) string {
	d := defaultDocs.actions[action]
	if d == nil {
		if line, ok := boundCommand(action); ok {
			return "runs :" + line
		}
		return ""
	}
	if inMode {
		if text, ok := d.in[modeName(mode)]; ok {
			return text
		}
	}
	return d.summary
}
