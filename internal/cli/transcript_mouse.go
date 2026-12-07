package cli

import (
	"strings"

	"github.com/mattn/go-runewidth"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

func (t *transcript) clickAt(row int, extend bool) bool {
	if row < 0 || row >= len(t.frameRefs) {
		return false
	}
	ref := t.frameRefs[row]
	if !ref.valid() {
		return false
	}
	if !extend && t.selection.active && t.selection.focus.nodeRef == ref {
		return t.toggleExpansionOf(ref)
	}
	t.stopFollowing()
	return t.selectRef(ref, extend)
}

func (t *transcript) clickable(row int) bool {
	return row >= 0 && row < len(t.frameRefs) && t.frameRefs[row].valid()
}

func (t *transcript) nodeAt(ref nodeRef) (node livedoc.Node, ok bool) {
	find := func(m aria.Message) {
		if ok || m.Turn != ref.turn {
			return
		}
		for i := range m.Nodes {
			if nodeRefAt(m, i) == ref {
				node, ok = m.Nodes[i], true
				return
			}
		}
	}
	for _, m := range t.messages() {
		find(m)
	}
	if open := t.openMessage(); open != nil {
		find(*open)
	}
	return node, ok
}

func (t *transcript) toggleExpansionOf(ref nodeRef) bool {
	if ref.meta > 0 {
		return t.toggleEntry(headOf(ref))
	}
	var targets []foldTarget
	if t.hasMeta(ref) {
		targets = append(targets, foldTarget{state: t.metaOpen, ref: ref, deltas: true})
	}
	if n, ok := t.nodeAt(ref); ok && nodeExpandable(n) {
		targets = append(targets, foldTarget{state: t.expanded, ref: ref})
	}
	return t.toggleFolds(targets)
}

func mouseHelpRows() []string {
	const keys = "mouse"
	const text = "click select · click again expand · wheel scroll"
	pad := helpKeyColumn - runewidth.StringWidth(keys)
	if pad < 1 {
		pad = 1
	}
	return []string{"  " + keys + strings.Repeat(" ", pad) + text}
}
