package ansi

import (
	"bytes"
	"html"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const (
	sourceOpen   = '\uFFF9'
	sourcePause  = '\uFFFA'
	sourceDigit0 = 0xE0100
	sourceBase   = 240

	offUnmapped = -1
	offEscape   = -2
)

func ReadSourceMark(s string) (off int, size int) {
	r, n := utf8.DecodeRuneInString(s)
	switch r {
	case sourcePause:
		return -1, n
	case sourceOpen:
		off, scale := 0, 1
		for n < len(s) {
			d, m := utf8.DecodeRuneInString(s[n:])
			if d < sourceDigit0 || d >= sourceDigit0+sourceBase {
				break
			}
			off += int(d-sourceDigit0) * scale
			scale *= sourceBase
			n += m
		}
		return off, n
	}
	return 0, 0
}

func hasSourceMarks(s string) bool {
	return strings.ContainsRune(s, sourceOpen) || strings.ContainsRune(s, sourcePause)
}

func appendOpen(b []byte, off int) []byte {
	b = utf8.AppendRune(b, sourceOpen)
	for {
		b = utf8.AppendRune(b, rune(sourceDigit0+off%sourceBase))
		off /= sourceBase
		if off == 0 {
			return b
		}
	}
}

type sourceSpan struct {
	text []rune
	off  []int
}

func (s *sourceSpan) add(r rune, off int) {
	s.text = append(s.text, r)
	s.off = append(s.off, off)
}

func (s *sourceSpan) addString(str string, off int) {
	for _, r := range str {
		s.add(r, off)
	}
}

func (s *sourceSpan) addSegment(source []byte, seg text.Segment) {
	for range seg.Padding {
		s.add(' ', offUnmapped)
	}
	for at := seg.Start; at < seg.Stop; {
		r, n := utf8.DecodeRune(source[at:seg.Stop])
		s.add(r, at)
		at += n
	}
}

func (s sourceSpan) String() string {
	return string(s.text)
}

func (s sourceSpan) encode(perWord bool) string {
	b := make([]byte, 0, len(s.text)*2+16)
	active, next := false, 0
	for i, r := range s.text {
		off := s.off[i]
		if off == offEscape {
			b = utf8.AppendRune(b, r)
			continue
		}
		if r == '\n' || (perWord && unicode.IsSpace(r)) {
			off = offUnmapped
		}
		if off < 0 {
			if active {
				b = utf8.AppendRune(b, sourcePause)
				active = false
			}
			b = utf8.AppendRune(b, r)
			continue
		}
		if !active || off != next {
			b = appendOpen(b, off)
			active = true
		}
		b = utf8.AppendRune(b, r)
		next = off + utf8.RuneLen(r)
	}
	if active {
		b = utf8.AppendRune(b, sourcePause)
	}
	return string(b)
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

func decodeSpan(s string) sourceSpan {
	var sp sourceSpan
	active, pos := false, 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			n := escapeLength(s[i:])
			sp.addString(s[i:i+n], offEscape)
			i += n
			continue
		}
		if off, n := ReadSourceMark(s[i:]); n > 0 {
			active, pos = off >= 0, off
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if active {
			sp.add(r, pos)
			pos += n
		} else {
			sp.add(r, offUnmapped)
		}
		i += n
	}
	return sp
}

func (s sourceSpan) unescapeHTML() sourceSpan {
	if !strings.ContainsRune(string(s.text), '&') {
		return s
	}
	var out sourceSpan
	for i := 0; i < len(s.text); {
		j := i + 1
		for j < len(s.text) && s.text[j] != '&' {
			j++
		}
		chunk := string(s.text[i:j])
		decoded := html.UnescapeString(chunk)
		if decoded == chunk {
			for k := i; k < j; k++ {
				out.add(s.text[k], s.off[k])
			}
			i = j
			continue
		}
		entity := entityLength(s.text[i:j], decoded)
		out.addString(html.UnescapeString(string(s.text[i:i+entity])), s.off[i])
		for k := i + entity; k < j; k++ {
			out.add(s.text[k], s.off[k])
		}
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

func escapablePunct(r rune) bool {
	return strings.ContainsRune("\\`*_{}[]<>()#+-.!|", r)
}

func (s sourceSpan) unescapePunct() sourceSpan {
	var out sourceSpan
	for i := 0; i < len(s.text); i++ {
		if s.text[i] == '\\' && i+1 < len(s.text) && escapablePunct(s.text[i+1]) {
			out.add(s.text[i+1], s.off[i+1])
			i++
			continue
		}
		out.add(s.text[i], s.off[i])
	}
	return out
}

func replaceEscapes(s string) string {
	if !hasSourceMarks(s) {
		return escapeReplacer.Replace(s)
	}
	return decodeSpan(s).unescapePunct().encode(false)
}

func transformMarked(s string, transform func(string) string) string {
	if !hasSourceMarks(s) {
		return transform(s)
	}
	sp := decodeSpan(s)
	out := []rune(transform(sp.String()))
	if len(out) != len(sp.text) {
		return string(out)
	}
	sp.text = out
	return sp.encode(false)
}

func perWordMarks(s string) string {
	if !hasSourceMarks(s) {
		return s
	}
	return decodeSpan(s).encode(true)
}

func markRendered(sp sourceSpan, rendered string) string {
	var out sourceSpan
	k := 0
	for i := 0; i < len(rendered); {
		if rendered[i] == 0x1b {
			n := escapeLength(rendered[i:])
			out.addString(rendered[i:i+n], offEscape)
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(rendered[i:])
		i += n
		if k < len(sp.text) && sp.text[k] == r {
			out.add(r, sp.off[k])
			k++
			continue
		}
		out.add(r, offUnmapped)
		k = len(sp.text)
	}
	return out.encode(false)
}

func remarkWrapped(in, out string) string {
	b := make([]byte, 0, len(out)+64)
	active, reopen, pos := false, false, 0
	breakLine := func() {
		if active {
			b = utf8.AppendRune(b, sourcePause)
			reopen = true
		}
		b = append(b, '\n')
	}
	i, j := 0, 0
	for i < len(in) || j < len(out) {
		if off, n := ReadSourceMark(in[i:]); n > 0 {
			active, reopen, pos = off >= 0, false, off
			b = append(b, in[i:i+n]...)
			i += n
			continue
		}
		switch {
		case i < len(in) && j < len(out) && in[i] == out[j]:
			if in[i] == 0x1b {
				n := escapeLength(in[i:])
				if !strings.HasPrefix(out[j:], in[i:i+n]) {
					return out
				}
				b = append(b, in[i:i+n]...)
				i, j = i+n, j+n
				continue
			}
			r, n := utf8.DecodeRuneInString(in[i:])
			if !strings.HasPrefix(out[j:], in[i:i+n]) {
				return out
			}
			if r == '\n' {
				if active {
					b = utf8.AppendRune(b, sourcePause)
					active, reopen = false, false
				}
				b = append(b, '\n')
			} else {
				if reopen && active {
					b = appendOpen(b, pos)
				}
				reopen = false
				b = append(b, in[i:i+n]...)
			}
			if active {
				pos += n
			}
			i, j = i+n, j+n
		case j < len(out) && out[j] == '\n':
			breakLine()
			j++
		case i < len(in):
			r, n := utf8.DecodeRuneInString(in[i:])
			if !unicode.IsSpace(r) {
				return out
			}
			if active {
				pos += n
			}
			i += n
		default:
			return out
		}
	}
	return string(b)
}

func stripSourceMarks(s string) string {
	if !hasSourceMarks(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if _, n := ReadSourceMark(s[i:]); n > 0 {
			i += n
			continue
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+n])
		i += n
	}
	return b.String()
}

func markedAs(plain string, sp sourceSpan) string {
	if len(sp.text) == 0 || sp.String() != plain {
		return plain
	}
	return sp.encode(false)
}

func (tr *ANSIRenderer) sourceToken(plain string, sp sourceSpan) string {
	if !tr.context.options.SourceOffsets {
		return plain
	}
	return markedAs(plain, sp)
}

func (tr *ANSIRenderer) inlineSpan(node ast.Node, source []byte) sourceSpan {
	var sp sourceSpan
	if !tr.context.options.SourceOffsets {
		return sp
	}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch t := c.(type) {
			case *ast.Text:
				sp.addSegment(source, t.Segment)
			case *ast.String:
				sp.addString(string(t.Value), offUnmapped)
			default:
				walk(c)
			}
		}
	}
	walk(node)
	return sp
}

func (tr *ANSIRenderer) linesSpan(lines *text.Segments, source []byte, plain string) sourceSpan {
	var sp sourceSpan
	if !tr.context.options.SourceOffsets {
		return sp
	}
	for i := 0; i < lines.Len(); i++ {
		sp.addSegment(source, lines.At(i))
	}
	if sp.String() != plain {
		return sourceSpan{}
	}
	return sp
}

func (tr *ANSIRenderer) labelSpan(label, source []byte) sourceSpan {
	var sp sourceSpan
	if !tr.context.options.SourceOffsets || len(label) == 0 {
		return sp
	}
	at := cap(source) - cap(label)
	if at < 0 || at+len(label) > len(source) || &source[at] != &label[0] {
		return sp
	}
	sp.addSegment(source, text.NewSegment(at, at+len(label)))
	return sp
}

func (s sourceSpan) under(plain string) sourceSpan {
	label := s.String()
	if len(s.text) == 0 || !strings.HasSuffix(plain, label) {
		return sourceSpan{}
	}
	var out sourceSpan
	out.addString(plain[:len(plain)-len(label)], offUnmapped)
	out.text = append(out.text, s.text...)
	out.off = append(out.off, s.off...)
	return out
}

func (tr *ANSIRenderer) destinationSpan(n *ast.Link, source []byte) sourceSpan {
	var sp sourceSpan
	if !tr.context.options.SourceOffsets || len(n.Destination) == 0 {
		return sp
	}
	end := -1
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			end = max(end, t.Segment.Stop)
		}
		return ast.WalkContinue, nil
	})
	if end < 0 || !bytes.HasPrefix(source[end:], []byte("](")) {
		return sp
	}
	at := end + 2
	if at < len(source) && source[at] == '<' {
		at++
	}
	if !bytes.HasPrefix(source[at:], n.Destination) {
		return sp
	}
	sp.addSegment(source, text.NewSegment(at, at+len(n.Destination)))
	return sp
}
