package render

import (
	"bytes"
	"strings"
	"sync"
	"unicode/utf8"

	"charm.land/glamour/v2/ansi"
	"github.com/mattn/go-runewidth"
)

func ProseSource(md string, width int) ([]string, [][]int) {
	text, back := stripEscapesMapped(md)
	if strings.Count(text, "```")%2 == 1 {
		text += "\n```"
	}
	rows, offs := proseRowsSource(text, width)
	rows = SanitizeRows(rows)
	rows, offs = hardWrapOverlongSource(rows, offs, width)
	for _, row := range offs {
		for c, at := range row {
			switch {
			case at < 0:
			case back != nil && at < len(back):
				row[c] = back[at]
			case back == nil && at < len(md):
			default:
				row[c] = -1
			}
		}
	}
	return rows, offs
}

func stripEscapesMapped(s string) (string, []int) {
	if !strings.ContainsRune(s, 0x1b) {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	back := make([]int, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			back = append(back, i)
			i++
			continue
		}
		i = skipEscape(s, i)
	}
	return b.String(), back
}

func proseRowsSource(md string, width int) ([]string, [][]int) {
	if !HasDiff(md) {
		return renderMarkdownSource(md, width)
	}
	var rows []string
	var offs [][]int
	var run []FencedLine
	inDiff := false
	flush := func() {
		if len(run) == 0 {
			return
		}
		lines := make([]string, len(run))
		for i, l := range run {
			lines[i] = l.Text
		}
		joined := strings.Join(lines, "\n")
		if inDiff {
			rows = append(rows, "")
			offs = append(offs, nil)
			for _, r := range DiffRows(joined, width-len(diffIndent)) {
				rows = append(rows, diffIndent+r)
				offs = append(offs, unmappedCells(diffIndent+r))
			}
			rows = append(rows, "")
			offs = append(offs, nil)
		} else {
			r, o := renderMarkdownSource(joined, width)
			for _, row := range o {
				for c, at := range row {
					if at >= 0 {
						row[c] = lineOffset(run, at)
					}
				}
			}
			rows, offs = append(rows, r...), append(offs, o...)
		}
		run = run[:0]
	}
	for _, l := range FencedLines(md) {
		if l.Diff != inDiff {
			flush()
			inDiff = l.Diff
		}
		run = append(run, l)
	}
	flush()
	return trimBlankEdgesSource(rows, offs)
}

func lineOffset(run []FencedLine, at int) int {
	for _, l := range run {
		if at <= len(l.Text) {
			return l.At + at
		}
		at -= len(l.Text) + 1
	}
	return -1
}

func unmappedCells(row string) []int {
	offs := make([]int, cells(row))
	for i := range offs {
		offs[i] = -1
	}
	return offs
}

func renderMarkdownSource(text string, width int) (rows []string, offs [][]int) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	plain := func() ([]string, [][]int) {
		var out []string
		for _, l := range strings.Split(text, "\n") {
			out = append(out, wrapPlain(l, width)...)
		}
		out = trimBlankEdges(out)
		cells := make([][]int, len(out))
		for i, r := range out {
			cells[i] = unmappedCells(r)
		}
		return out, cells
	}
	defer func() {
		if r := recover(); r != nil {
			rows, offs = plain()
		}
	}()
	out, source, back, err := renderLockedSource(text, width)
	if err != nil || out == "" {
		return plain()
	}
	lines := trimBlankEdges(strings.Split(strings.TrimRight(out, "\n"), "\n"))
	rows = make([]string, len(lines))
	offs = make([][]int, len(lines))
	for i, line := range lines {
		rows[i], offs[i] = decodeRow(line, source)
		for c, at := range offs[i] {
			if at >= 0 {
				offs[i][c] = back[at]
			}
		}
	}
	return rows, offs
}

func trimBlankEdgesSource(rows []string, offs [][]int) ([]string, [][]int) {
	for len(rows) > 0 && visiblyBlank(rows[0]) {
		rows, offs = rows[1:], offs[1:]
	}
	for len(rows) > 0 && visiblyBlank(rows[len(rows)-1]) {
		rows, offs = rows[:len(rows)-1], offs[:len(offs)-1]
	}
	return rows, offs
}

var (
	sourceRendererMu    sync.Mutex
	sourceRendererCache = map[int]*markdownRenderer{}
)

func renderLockedSource(text string, width int) (string, []byte, []int, error) {
	sourceRendererMu.Lock()
	defer sourceRendererMu.Unlock()
	r, ok := sourceRendererCache[width]
	if !ok {
		r = newRenderer(width, true)
		sourceRendererCache[width] = r
	}
	stripped, back := stripLayoutMarksMapped(text)
	out, source, err := r.render(stripped)
	if err != nil {
		return "", nil, nil, err
	}
	held := heldBack(stripped, source)
	for i, at := range held {
		held[i] = back[at]
	}
	return out, source, held, nil
}

func stripLayoutMarksMapped(md string) ([]byte, []int) {
	out := make([]byte, 0, len(md))
	back := make([]int, 0, len(md)+1)
	for i := 0; i < len(md); {
		r, n := utf8.DecodeRuneInString(md[i:])
		if r == '\u2060' || r == '\u2063' || r == '\u2064' {
			i += n
			continue
		}
		for k := range n {
			out = append(out, md[i+k])
			back = append(back, i+k)
		}
		i += n
	}
	return out, back
}

func heldBack(stripped, held []byte) []int {
	back := make([]int, len(held))
	for i, j := 0, 0; j < len(held); {
		if i < len(stripped) && stripped[i] == '-' && bytes.HasPrefix(held[j:], []byte(heldHyphen)) {
			for k := range len(heldHyphen) {
				back[j+k] = i
			}
			i, j = i+1, j+len(heldHyphen)
			continue
		}
		back[j] = min(i, len(stripped)-1)
		i, j = i+1, j+1
	}
	return back
}

func decodeRow(row string, source []byte) (string, []int) {
	var b strings.Builder
	b.Grow(len(row))
	var offs []int
	active, pos := false, 0
	for i := 0; i < len(row); {
		if row[i] == 0x1b {
			j := skipEscape(row, i)
			b.WriteString(row[i:j])
			i = j
			continue
		}
		if off, n := ansi.ReadSourceMark(row[i:]); n > 0 {
			active, pos = off >= 0, off
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(row[i:])
		b.WriteString(row[i : i+n])
		i += n
		at := -1
		if active {
			want := []byte(string(r))
			if r == '-' && bytes.HasPrefix(source[min(pos, len(source)):], []byte(heldHyphen)) {
				want = []byte(heldHyphen)
			}
			if bytes.HasPrefix(source[min(pos, len(source)):], want) {
				at = pos
				pos += len(want)
			} else {
				active = false
			}
		}
		for range runewidth.RuneWidth(r) {
			offs = append(offs, at)
		}
	}
	return b.String(), offs
}

func stripSourceMarks(s string) string {
	if !strings.ContainsRune(s, '\uFFF9') && !strings.ContainsRune(s, '\uFFFA') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if _, n := ansi.ReadSourceMark(s[i:]); n > 0 {
			i += n
			continue
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+n])
		i += n
	}
	return b.String()
}

func hardWrapOverlongSource(rows []string, offs [][]int, width int) ([]string, [][]int) {
	if width <= 0 {
		return rows, offs
	}
	var outRows []string
	var outOffs [][]int
	for i, r := range rows {
		if cells(r) <= width {
			outRows, outOffs = append(outRows, r), append(outOffs, offs[i])
			continue
		}
		row := offs[i]
		for _, part := range splitToWidth(r, width) {
			n := min(cells(part), len(row))
			outRows, outOffs = append(outRows, part), append(outOffs, row[:n])
			row = row[n:]
		}
	}
	return outRows, outOffs
}
