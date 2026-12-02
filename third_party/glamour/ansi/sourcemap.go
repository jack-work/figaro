package ansi

import (
	"bytes"
	"html"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

type SourceRange struct {
	Start, End, Src int
}

type sourceMaps struct {
	of    map[*bytes.Buffer][]SourceRange
	final []SourceRange
	base  int
}

const (
	srcChrome = -1
	srcEscape = -2
)

type runeMap struct {
	r   []rune
	src []int
}

func (m *runeMap) add(r rune, src int) {
	m.r = append(m.r, r)
	m.src = append(m.src, src)
}

func (m *runeMap) addString(s string, src int) {
	for _, r := range s {
		m.add(r, src)
	}
}

func (m *runeMap) addSegment(source []byte, seg text.Segment) {
	for range seg.Padding {
		m.add(' ', srcChrome)
	}
	for at := seg.Start; at < seg.Stop; {
		r, n := utf8.DecodeRune(source[at:seg.Stop])
		m.add(r, at)
		at += n
	}
}

func (m *runeMap) append(o runeMap) {
	m.r = append(m.r, o.r...)
	m.src = append(m.src, o.src...)
}

func (m runeMap) String() string { return string(m.r) }

func (m runeMap) mapped() bool {
	for _, s := range m.src {
		if s >= 0 {
			return true
		}
	}
	return false
}

func chromeMap(s string) runeMap {
	var m runeMap
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			n := escapeLength(s[i:])
			m.addString(s[i:i+n], srcEscape)
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		m.add(r, srcChrome)
		i += n
	}
	return m
}

func runeMapOf(s string, ranges []SourceRange) runeMap {
	var m runeMap
	k, acc := 0, 0
	for i := 0; i < len(s); {
		for k < len(ranges) && ranges[k].End <= i {
			k++
			acc = 0
		}
		if s[i] == 0x1b {
			n := escapeLength(s[i:])
			m.addString(s[i:i+n], srcEscape)
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		src := srcChrome
		if k < len(ranges) && ranges[k].Start <= i {
			src = ranges[k].Src + acc
			acc += n
		}
		m.add(r, src)
		i += n
	}
	return m
}

func (m runeMap) ranges(base int) []SourceRange {
	var out []SourceRange
	at := base
	for i, r := range m.r {
		n := utf8.RuneLen(r)
		if src := m.src[i]; src >= 0 {
			if k := len(out) - 1; k >= 0 && out[k].End == at && out[k].Src+(at-out[k].Start) == src {
				out[k].End = at + n
			} else {
				out = append(out, SourceRange{Start: at, End: at + n, Src: src})
			}
		}
		at += n
	}
	return out
}

func escapeLength(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch s[1] {
	case '[':
		i := 2
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
			i++
		}
		return min(i+1, len(s))
	case ']', 'P', 'X', '^', '_':
		for i := 2; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
		}
		return len(s)
	}
	i := 1
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	return min(i+1, len(s))
}

func (m runeMap) unescapeHTML() runeMap {
	if !strings.ContainsRune(m.String(), '&') {
		return m
	}
	var out runeMap
	for i := 0; i < len(m.r); {
		j := i + 1
		for j < len(m.r) && m.r[j] != '&' {
			j++
		}
		chunk := string(m.r[i:j])
		decoded := html.UnescapeString(chunk)
		if decoded == chunk {
			out.r = append(out.r, m.r[i:j]...)
			out.src = append(out.src, m.src[i:j]...)
			i = j
			continue
		}
		entity := entityLength(m.r[i:j], decoded)
		out.addString(html.UnescapeString(string(m.r[i:i+entity])), m.src[i])
		out.r = append(out.r, m.r[i+entity:j]...)
		out.src = append(out.src, m.src[i+entity:j]...)
		i = j
	}
	return out
}

func entityLength(chunk []rune, decoded string) int {
	for k := 2; k < len(chunk); k++ {
		if html.UnescapeString(string(chunk[:k]))+string(chunk[k:]) == decoded {
			return k
		}
	}
	return len(chunk)
}

func (m runeMap) unescapePunct() runeMap {
	var out runeMap
	for i := 0; i < len(m.r); i++ {
		if m.r[i] == '\\' && i+1 < len(m.r) && strings.ContainsRune("\\`*_{}[]<>()#+-.!|", m.r[i+1]) {
			out.add(m.r[i+1], m.src[i+1])
			i++
			continue
		}
		out.add(m.r[i], m.src[i])
	}
	return out
}

func (m runeMap) transformed(s string) runeMap {
	r := []rune(s)
	if len(r) != len(m.r) {
		return chromeMap(s)
	}
	return runeMap{r: r, src: m.src}
}

func (m runeMap) formatted(format, out string) runeMap {
	probe, err := formatToken(format, "\x00")
	if err != nil || strings.Count(probe, "\x00") != 1 {
		return chromeMap(out)
	}
	pre, post, _ := strings.Cut(probe, "\x00")
	f := chromeMap(pre)
	f.append(m)
	f.append(chromeMap(post))
	if f.String() != out {
		return chromeMap(out)
	}
	return f
}

func (ctx RenderContext) mapping() bool {
	return ctx.maps != nil
}

func (ctx RenderContext) rangesOf(w io.Writer) []SourceRange {
	if b, ok := w.(*bytes.Buffer); ok && ctx.maps != nil {
		return ctx.maps.of[b]
	}
	return nil
}

func (ctx RenderContext) forget(b *bytes.Buffer) {
	if ctx.maps != nil {
		delete(ctx.maps.of, b)
	}
}

func (ctx RenderContext) addRanges(w io.Writer, at int, rs []SourceRange) {
	b, ok := w.(*bytes.Buffer)
	if !ok || ctx.maps == nil || len(rs) == 0 {
		return
	}
	cur := ctx.maps.of[b]
	for _, r := range rs {
		cur = append(cur, SourceRange{Start: r.Start + at, End: r.End + at, Src: r.Src})
	}
	ctx.maps.of[b] = cur
}

func bufferLen(w io.Writer) int {
	if b, ok := w.(*bytes.Buffer); ok {
		return b.Len()
	}
	return 0
}

func (ctx RenderContext) writeMapped(w io.Writer, s string, rs []SourceRange) {
	at := bufferLen(w)
	_, _ = io.WriteString(w, s)
	ctx.addRanges(w, at, rs)
}

func (ctx RenderContext) copyMapped(dst io.Writer, src *bytes.Buffer) {
	ctx.writeMapped(dst, src.String(), ctx.rangesOf(src))
}

func (ctx RenderContext) through(w io.Writer, in string, inRanges []SourceRange, indent int, write func()) {
	if !ctx.mapping() || len(inRanges) == 0 {
		write()
		return
	}
	at := bufferLen(w)
	write()
	b, ok := w.(*bytes.Buffer)
	if !ok {
		return
	}
	out := b.String()[at:]
	ctx.addRanges(w, at, alignLines(placedOf(in, inRanges), out, indent))
}

type placed struct {
	r   rune
	at  int
	src int
}

func placedOf(s string, ranges []SourceRange) []placed {
	out := make([]placed, 0, len(s)/2)
	k, acc := 0, 0
	for i := 0; i < len(s); {
		for k < len(ranges) && ranges[k].End <= i {
			k++
			acc = 0
		}
		if s[i] == 0x1b {
			i += escapeLength(s[i:])
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		src := srcChrome
		if k < len(ranges) && ranges[k].Start <= i {
			src = ranges[k].Src + acc
			acc += n
		}
		out = append(out, placed{r: r, at: i, src: src})
		i += n
	}
	return out
}

func visible(m runeMap) []placed {
	out := make([]placed, 0, len(m.r))
	at := 0
	for i, r := range m.r {
		if m.src[i] != srcEscape {
			out = append(out, placed{r: r, at: at, src: m.src[i]})
		}
		at += utf8.RuneLen(r)
	}
	return out
}

func lines(v []placed) [][]placed {
	var out [][]placed
	start := 0
	for i, p := range v {
		if p.r == '\n' {
			out = append(out, v[start:i])
			start = i + 1
		}
	}
	return append(out, v[start:])
}

func rangesOfPlaced(v []placed) []SourceRange {
	var out []SourceRange
	for _, p := range v {
		if p.src < 0 {
			continue
		}
		n := utf8.RuneLen(p.r)
		if k := len(out) - 1; k >= 0 && out[k].End == p.at && out[k].Src+(p.at-out[k].Start) == p.src {
			out[k].End = p.at + n
			continue
		}
		out = append(out, SourceRange{Start: p.at, End: p.at + n, Src: p.src})
	}
	return out
}

func alignLines(in []placed, out string, indent int) []SourceRange {
	inLines := lines(in)
	outV := placedOf(out, nil)
	outLines := lines(outV)
	for i, ol := range outLines {
		if i >= len(inLines) {
			break
		}
		il := inLines[i]
		if !mappedPlaced(il) {
			continue
		}
		k := findRun(ol, il, indent)
		if k < 0 {
			continue
		}
		for t := range il {
			ol[k+t].src = il[t].src
		}
	}
	return rangesOfPlaced(outV)
}

func mappedPlaced(v []placed) bool {
	for _, p := range v {
		if p.src >= 0 {
			return true
		}
	}
	return false
}

func runAt(hay, needle []placed, k int) bool {
	if k < 0 || k+len(needle) > len(hay) {
		return false
	}
	for t := range needle {
		if hay[k+t].r != needle[t].r {
			return false
		}
	}
	return true
}

func findRun(hay, needle []placed, hint int) int {
	if runAt(hay, needle, hint) {
		return hint
	}
	for k := 0; k+len(needle) <= len(hay); k++ {
		if runAt(hay, needle, k) {
			return k
		}
	}
	return -1
}

func alignWrapped(iv []placed, out string) []SourceRange {
	ov := placedOf(out, nil)
	i, j := 0, 0
	for i < len(iv) && j < len(ov) {
		switch {
		case iv[i].r == ov[j].r:
			ov[j].src = iv[i].src
			i++
			j++
		case ov[j].r == '\n':
			j++
		case unicode.IsSpace(iv[i].r):
			i++
		default:
			return rangesOfPlaced(ov[:j])
		}
	}
	return rangesOfPlaced(ov)
}

func alignSequence(in runeMap, out string) []SourceRange {
	iv := visible(in)
	ov := placedOf(out, nil)
	for j := range ov {
		if j >= len(iv) || iv[j].r != ov[j].r {
			return rangesOfPlaced(ov[:j])
		}
		ov[j].src = iv[j].src
	}
	return rangesOfPlaced(ov)
}

func (tr *ANSIRenderer) inlineMap(node ast.Node, source []byte) runeMap {
	var m runeMap
	if !tr.context.mapping() {
		return m
	}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch t := c.(type) {
			case *ast.Text:
				m.addSegment(source, t.Segment)
			case *ast.String:
				m.addString(string(t.Value), srcChrome)
			default:
				walk(c)
			}
		}
	}
	walk(node)
	return m
}

func (tr *ANSIRenderer) linesMap(lines *text.Segments, source []byte) runeMap {
	var m runeMap
	if !tr.context.mapping() {
		return m
	}
	for i := 0; i < lines.Len(); i++ {
		m.addSegment(source, lines.At(i))
	}
	return m
}

func (tr *ANSIRenderer) labelMap(label, source []byte) runeMap {
	var m runeMap
	if !tr.context.mapping() || len(label) == 0 {
		return m
	}
	at := cap(source) - cap(label)
	if at < 0 || at+len(label) > len(source) || &source[at] != &label[0] {
		return m
	}
	m.addSegment(source, text.NewSegment(at, at+len(label)))
	return m
}

func (m runeMap) under(plain string) runeMap {
	label := m.String()
	if len(m.r) == 0 || !strings.HasSuffix(plain, label) {
		return runeMap{}
	}
	out := chromeMap(plain[:len(plain)-len(label)])
	out.append(m)
	return out
}

func (tr *ANSIRenderer) destinationMap(n *ast.Link, source []byte) runeMap {
	var m runeMap
	if !tr.context.mapping() || len(n.Destination) == 0 {
		return m
	}
	end := -1
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			end = max(end, t.Segment.Stop)
		}
		return ast.WalkContinue, nil
	})
	if end < 0 || !bytes.HasPrefix(source[end:], []byte("](")) {
		return m
	}
	at := end + 2
	if at < len(source) && source[at] == '<' {
		at++
	}
	if !bytes.HasPrefix(source[at:], n.Destination) {
		return m
	}
	m.addSegment(source, text.NewSegment(at, at+len(n.Destination)))
	return m
}

func matchedMap(plain string, m runeMap) runeMap {
	if m.String() != plain {
		return runeMap{}
	}
	return m
}

func (r *ANSIRenderer) SourceRanges() []SourceRange {
	if r.context.maps == nil {
		return nil
	}
	return r.context.maps.final
}

func shifted(rs []SourceRange, by int) []SourceRange {
	out := make([]SourceRange, len(rs))
	for i, r := range rs {
		out[i] = SourceRange{Start: r.Start + by, End: r.End + by, Src: r.Src}
	}
	return out
}

func (ctx RenderContext) wrapBlock(block *bytes.Buffer, s string, width int, breakpoints string) (string, []SourceRange) {
	flow := lipgloss.Wrap(s, width, breakpoints)
	ranges := ctx.rangesOf(block)
	if len(ranges) == 0 {
		return flow, nil
	}
	return flow, alignWrapped(placedOf(s, ranges), flow)
}

func marginIndent(rules StyleBlock) int {
	n := 0
	if rules.Indent != nil {
		n += int(*rules.Indent)
	}
	if rules.Margin != nil {
		n += int(*rules.Margin)
	}
	token := " "
	if rules.IndentToken != nil {
		token = *rules.IndentToken
	}
	return n * utf8.RuneCountInString(token)
}

func tableRanges(out string, t *table.Table, cells [][]runeMap) []SourceRange {
	widths, heights := t.Layout()
	if t.GetBorderRow() || len(heights) != len(cells) {
		return nil
	}
	ov := placedOf(out, nil)
	rows := lines(ov)
	line := btoi(t.GetBorderTop())
	start := make([]int, len(heights))
	for r, h := range heights {
		start[r] = line
		line += h
		if r == 0 && t.GetBorderHeader() {
			line++
		}
	}
	xs := make([]int, len(widths))
	x := btoi(t.GetBorderLeft())
	for c, w := range widths {
		xs[c] = x
		x += w + btoi(t.GetBorderColumn())
	}
	for r, row := range cells {
		for c, cell := range row {
			if c >= len(widths) || !cell.mapped() {
				continue
			}
			var segs [][]placed
			for l := start[r]; l < start[r]+heights[r] && l < len(rows); l++ {
				segs = append(segs, columnOf(rows[l], xs[c], xs[c]+widths[c]))
			}
			alignCell(visible(cell), segs)
		}
	}
	return rangesOfPlaced(ov)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func columnOf(row []placed, from, to int) []placed {
	col := 0
	lo, hi := -1, len(row)
	for i, p := range row {
		if col >= from && lo < 0 {
			lo = i
		}
		if col >= to {
			hi = i
			break
		}
		col += ansiWidth(p.r)
	}
	if lo < 0 {
		return nil
	}
	return row[lo:hi]
}

func alignCell(cell []placed, segs [][]placed) {
	p := 0
	for _, seg := range segs {
		for len(seg) > 0 && seg[0].r == ' ' {
			seg = seg[1:]
		}
		for len(seg) > 0 && seg[len(seg)-1].r == ' ' {
			seg = seg[:len(seg)-1]
		}
		if len(seg) == 0 {
			continue
		}
		for p < len(cell) && unicode.IsSpace(cell[p].r) {
			p++
		}
		for i := range seg {
			if p >= len(cell) || cell[p].r != seg[i].r {
				return
			}
			seg[i].src = cell[p].src
			p++
		}
	}
}

func ansiWidth(r rune) int {
	return xansi.StringWidth(string(r))
}
