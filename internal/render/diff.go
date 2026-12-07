package render

import (
	"strings"

	"github.com/jack-work/figaro/internal/term"
)

var diffFences = map[string]bool{"diff": true, "figdiff": true, "patch": true}

func fenceTag(line string) (string, bool) {
	t := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(t, "```") && !strings.HasPrefix(t, "~~~") {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(strings.Trim(t[3:], "`~"))), true
}

func IsDiffFence(line string) bool {
	tag, ok := fenceTag(line)
	return ok && diffFences[tag]
}

type FencedLine struct {
	Text string
	Diff bool
	At   int
}

func FencedLines(text string) []FencedLine {
	raw := strings.Split(text, "\n")
	out := make([]FencedLine, 0, len(raw))
	inDiff := false
	at := 0
	for _, l := range raw {
		lineAt := at
		at += len(l) + 1
		tag, isFence := fenceTag(l)
		switch {
		case isFence && inDiff:
			inDiff = false
			continue
		case isFence && diffFences[tag]:
			inDiff = true
			continue
		}
		out = append(out, FencedLine{Text: l, Diff: inDiff, At: lineAt})
	}
	return out
}

func HasDiff(text string) bool {
	for _, l := range strings.Split(text, "\n") {
		if IsDiffFence(l) {
			return true
		}
	}
	return false
}

func DiffPaint(src string) func(string) string {
	switch {
	case strings.HasPrefix(src, "+++"), strings.HasPrefix(src, "---"):
		return term.Label
	case strings.HasPrefix(src, "@@"):
		return term.Cyan
	case strings.HasPrefix(src, "+"):
		return term.DiffAdd
	case strings.HasPrefix(src, "-"):
		return term.DiffDel
	}
	return func(s string) string { return s }
}

func DiffRows(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	var out []string
	for _, src := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		paint := DiffPaint(src)
		for _, w := range wrapPlain(src, width) {
			out = append(out, paint(w))
		}
	}
	return out
}
