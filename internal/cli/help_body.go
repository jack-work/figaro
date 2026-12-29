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
	var segs [][]helpKeySeg
	var texts []string
	complete := true
	for _, name := range parts {
		part := helpKeySegments(name, from, all)
		if len(part) == 0 {
			complete = false
			continue
		}
		segs = append(segs, part)
		texts = append(texts, helpTextFor(defaultDocs.actions[name], from, all))
	}
	if len(segs) == 0 {
		return ""
	}
	text := strings.Join(texts, " / ")
	if d.row != "" && complete {
		text = d.row
	}
	return helpLine(helpKeysColumn(segs), text)
}

func helpKeysColumn(parts [][]helpKeySeg) string {
	shared := parts[0][0].qual
	for _, part := range parts {
		for _, seg := range part {
			if seg.qual != shared {
				shared = ""
			}
		}
	}
	spelled := make([]string, len(parts))
	for i, part := range parts {
		spelled[i] = joinHelpSegs(part, shared != "")
	}
	return shared + strings.Join(spelled, " · ")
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

type helpKeySeg struct {
	qual string
	keys string
}

func helpKeySegments(action string, from keyMode, all bool) []helpKeySeg {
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
	segs := make([]helpKeySeg, len(spelled))
	for i, s := range spelled {
		segs[i] = helpKeySeg{keys: s}
		if all {
			segs[i].qual = helpModeQualifier(confined[s])
		}
	}
	return segs
}

func joinHelpSegs(segs []helpKeySeg, bare bool) string {
	spelled := make([]string, len(segs))
	for i, seg := range segs {
		spelled[i] = seg.keys
		if !bare {
			spelled[i] = seg.qual + seg.keys
		}
	}
	return strings.Join(spelled, "/")
}

func helpKeysFor(action string, from keyMode, all bool) string {
	return joinHelpSegs(helpKeySegments(action, from, all), false)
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
		what, ok := boundLine(bd.action)
		if !ok || bd.modes == 0 || (!all && bd.modes&(1<<from) == 0) {
			continue
		}
		s := helpChordSpelling(bd)
		if seen[s+bd.action] {
			continue
		}
		seen[s+bd.action] = true
		out = append(out, helpLine(s, what))
	}
	return out
}

func boundLine(action string) (string, bool) {
	if line, ok := boundCommand(action); ok {
		return commandAction + line, true
	}
	if spec, ok := boundProgram(action); ok {
		return spec + " on the text under the cursor", true
	}
	return "", false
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
		if what, ok := boundLine(action); ok {
			return "runs " + what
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
