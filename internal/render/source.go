package render

import (
	"bytes"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"charm.land/glamour/v2/ansi"
	"github.com/jack-work/figaro/internal/term"
)

type Piece struct {
	Col, Src int
}

type RowMap []Piece

func (m RowMap) At(col int) (int, bool) {
	i := sort.Search(len(m), func(i int) bool { return m[i].Col > col }) - 1
	if i < 0 || m[i].Src < 0 {
		return 0, false
	}
	return m[i].Src + col - m[i].Col, true
}

type srcRow struct {
	s   string
	src []int
}

func visibleRunes(s string) []rune {
	out := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		out = append(out, r)
		i += n
	}
	return out
}

func sourceRows(out string, ranges []ansi.SourceRange) []srcRow {
	lines := strings.Split(out, "\n")
	rows := make([]srcRow, len(lines))
	if ranges == nil {
		for i, l := range lines {
			rows[i] = srcRow{s: l}
		}
		return rows
	}
	at, k := 0, 0
	acc := 0
	for i, l := range lines {
		src := make([]int, 0, len(l))
		for j := 0; j < len(l); {
			pos := at + j
			for k < len(ranges) && ranges[k].End <= pos {
				k++
				acc = 0
			}
			if l[j] == 0x1b {
				j = skipEscape(l, j)
				continue
			}
			_, n := utf8.DecodeRuneInString(l[j:])
			s := -1
			if k < len(ranges) && ranges[k].Start <= pos {
				s = ranges[k].Src + acc
				acc += n
			}
			src = append(src, s)
			j += n
		}
		rows[i] = srcRow{s: l, src: src}
		at += len(l) + 1
	}
	return rows
}

func (r srcRow) to(s string) srcRow {
	if r.src == nil || s == r.s {
		return srcRow{s: s, src: r.src}
	}
	old, now := visibleRunes(r.s), visibleRunes(s)
	src := make([]int, len(now))
	for i := range src {
		src[i] = -1
	}
	head := 0
	for head < len(old) && head < len(now) && old[head] == now[head] {
		src[head] = r.src[head]
		head++
	}
	for tail := 1; tail <= len(old)-head && tail <= len(now)-head && old[len(old)-tail] == now[len(now)-tail]; tail++ {
		src[len(now)-tail] = r.src[len(old)-tail]
	}
	return srcRow{s: s, src: src}
}

func (r srcRow) replaced(s string) srcRow {
	if r.src == nil || len(visibleRunes(s)) != len(r.src) {
		return r.to(s)
	}
	return srcRow{s: s, src: r.src}
}

func (r srcRow) dropping(s string) srcRow {
	if r.src == nil || s == r.s {
		return srcRow{s: s, src: r.src}
	}
	old, now := visibleRunes(r.s), visibleRunes(s)
	src := make([]int, len(now))
	i := 0
	for j := range now {
		for i < len(old) && old[i] != now[j] {
			i++
		}
		if i == len(old) {
			return r.to(s)
		}
		src[j] = r.src[i]
		i++
	}
	return srcRow{s: s, src: src}
}

func ProseSource(md string, width int) ([]string, []RowMap) {
	text, back := stripEscapesMapped(md)
	if strings.Count(text, "```")%2 == 1 {
		text += "\n```"
	}
	rows := proseRowsSource(text, width)
	for i := range rows {
		rows[i].s = SanitizeForTerminal(rows[i].s)
	}
	rows = hardWrapOverlongSource(rows, width)
	runeAt := runeIndex(md)
	out := make([]string, len(rows))
	maps := make([]RowMap, len(rows))
	for i, r := range rows {
		out[i] = r.s
		maps[i] = pieces(r.src, func(at int) int {
			if back != nil {
				if at >= len(back) {
					return -1
				}
				at = back[at]
			}
			if at >= len(md) {
				return -1
			}
			return runeAt[at]
		})
	}
	return out, maps
}

func runeIndex(s string) []int {
	idx := make([]int, len(s)+1)
	n := 0
	for i := range s {
		for k := i; k < len(s) && (k == i || !utf8.RuneStart(s[k])); k++ {
			idx[k] = n
		}
		n++
	}
	idx[len(s)] = n
	return idx
}

func pieces(src []int, toRune func(int) int) RowMap {
	var m RowMap
	prev := -2
	for col, at := range src {
		r := -1
		if at >= 0 {
			r = toRune(at)
		}
		switch {
		case r < 0 && prev == -1:
		case r >= 0 && prev >= 0 && r == prev+1:
		default:
			m = append(m, Piece{Col: col, Src: r})
		}
		if r < 0 {
			prev = -1
		} else {
			prev = r
		}
	}
	if prev >= 0 {
		m = append(m, Piece{Col: len(src), Src: -1})
	}
	return m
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

func proseRowsSource(md string, width int) []srcRow {
	if !HasDiff(md) {
		return renderMarkdownSource(md, width)
	}
	var out []srcRow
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
			out = append(out, srcRow{})
			for _, r := range DiffRows(joined, width-len(diffIndent)) {
				out = append(out, unmappedRow(diffIndent+r))
			}
			out = append(out, srcRow{})
		} else {
			for _, r := range renderMarkdownSource(joined, width) {
				for c, at := range r.src {
					if at >= 0 {
						r.src[c] = lineOffset(run, at)
					}
				}
				out = append(out, r)
			}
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
	return trimBlankEdgesSource(out)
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

func unmappedRow(s string) srcRow {
	src := make([]int, len(visibleRunes(s)))
	for i := range src {
		src[i] = -1
	}
	return srcRow{s: s, src: src}
}

func renderMarkdownSource(text string, width int) (rows []srcRow) {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	plain := func() []srcRow {
		var out []srcRow
		for _, l := range strings.Split(text, "\n") {
			for _, r := range wrapPlain(l, width) {
				out = append(out, unmappedRow(r))
			}
		}
		return trimBlankEdgesSource(out)
	}
	defer func() {
		if r := recover(); r != nil {
			rows = plain()
		}
	}()
	rows, err := renderLockedSource(text, width)
	if err != nil || rows == nil {
		return plain()
	}
	return trimBlankEdgesSource(rows)
}

func trimBlankEdgesSource(rows []srcRow) []srcRow {
	for len(rows) > 0 && visiblyBlank(rows[0].s) {
		rows = rows[1:]
	}
	for len(rows) > 0 && visiblyBlank(rows[len(rows)-1].s) {
		rows = rows[:len(rows)-1]
	}
	return rows
}

var (
	sourceRendererMu    sync.Mutex
	sourceRendererCache = map[rendererKey]*markdownRenderer{}
)

func renderLockedSource(text string, width int) ([]srcRow, error) {
	sourceRendererMu.Lock()
	defer sourceRendererMu.Unlock()
	key := rendererKey{width, term.Enabled()}
	r, ok := sourceRendererCache[key]
	if !ok {
		r = newRenderer(width, true)
		sourceRendererCache[key] = r
	}
	stripped, back := stripLayoutMarksMapped(text)
	rows, source, err := r.renderSource(stripped)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || (len(rows) == 1 && rows[0].s == "") {
		return nil, nil
	}
	for len(rows) > 0 && rows[len(rows)-1].s == "" {
		rows = rows[:len(rows)-1]
	}
	if len(rows) == 0 {
		return []srcRow{}, nil
	}
	held := heldBack(stripped, source)
	for _, row := range rows {
		for c, at := range row.src {
			if at >= 0 {
				row.src[c] = back[held[at]]
			}
		}
	}
	return rows, nil
}

func stripLayoutMarksMapped(md string) ([]byte, []int) {
	out := make([]byte, 0, len(md))
	back := make([]int, 0, len(md))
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

func hardWrapOverlongSource(rows []srcRow, width int) []srcRow {
	if width <= 0 {
		return rows
	}
	var out []srcRow
	for _, r := range rows {
		if cells(r.s) <= width {
			out = append(out, r)
			continue
		}
		src := r.src
		for _, part := range splitToWidth(r.s, width) {
			n := min(len(visibleRunes(part)), len(src))
			out = append(out, srcRow{s: part, src: src[:n]})
			src = src[n:]
		}
	}
	return out
}
