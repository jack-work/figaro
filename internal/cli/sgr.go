package cli

import (
	"math"
	"strings"
	"unicode/utf8"
)

type sgrColorKind uint8

const (
	colorDefault sgrColorKind = iota
	colorBasic
	color256
	colorRGB
)

type sgrColor struct {
	kind    sgrColorKind
	a, b, c uint8
}

const (
	attrBold uint16 = 1 << iota
	attrFaint
	attrItalic
	attrUnderline
	attrBlink
	attrReverse
	attrConceal
	attrStrike
)

type sgrState struct {
	attrs   uint16
	attrsKn uint16
	fg, bg  sgrColor
	fgKn    bool
	bgKn    bool
	opaque  uint32
}

const attrAllKnown = attrBold | attrFaint | attrItalic | attrUnderline |
	attrBlink | attrReverse | attrConceal | attrStrike

func sgrDefault() sgrState {
	return sgrState{attrsKn: attrAllKnown, fgKn: true, bgKn: true}
}

func (a sgrState) equal(b sgrState) bool {
	if a.opaque != 0 || b.opaque != 0 {
		return false
	}
	if a.attrsKn != b.attrsKn || a.attrs&a.attrsKn != b.attrs&b.attrsKn {
		return false
	}
	if a.fgKn != b.fgKn || (a.fgKn && a.fg != b.fg) {
		return false
	}
	return a.bgKn == b.bgKn && (!a.bgKn || a.bg == b.bg)
}

type escKind uint8

const (
	escSGR escKind = iota
	escNeutral
	escOpaque
)

const csiRenditionNeutral = "ABCDEFGHJKLMPSTX`ade"

func classifyEsc(s string, i int) (int, escKind) {
	if i+1 >= len(s) {
		return len(s), escOpaque
	}
	if s[i+1] != '[' {
		return i + 2, escOpaque
	}
	j := i + 2
	private := false
	for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
		if s[j] == ':' || s[j] >= '<' {
			private = true
		}
		j++
	}
	intermediate := false
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		intermediate = true
		j++
	}
	if j >= len(s) {
		return len(s), escOpaque
	}
	final := s[j]
	j++
	if private || intermediate {
		return j, escOpaque
	}
	if final == 'm' {
		return j, escSGR
	}
	if strings.IndexByte(csiRenditionNeutral, final) >= 0 {
		return j, escNeutral
	}
	return j, escOpaque
}

func sgrParam(params string, i int) (val int, next int, ok bool) {
	digits := 0
	for i < len(params) {
		c := params[i]
		if c == ';' {
			return val, i + 1, true
		}
		if c < '0' || c > '9' {
			return 0, len(params), false
		}
		if digits == 4 {
			return 0, len(params), false
		}
		val = val*10 + int(c-'0')
		digits++
		i++
	}
	return val, i, true
}

func applySGRParams(st sgrState, params string, tok *uint32) (out sgrState, absolute bool) {
	if params == "" {
		return sgrDefault(), true
	}
	blur := func() (sgrState, bool) {
		*tok++
		st.opaque = *tok
		return st, absolute
	}
	set := func(bit uint16, on bool) {
		st.attrsKn |= bit
		if on {
			st.attrs |= bit
		} else {
			st.attrs &^= bit
		}
	}
	for i, pending := 0, true; pending; {
		p, next, ok := sgrParam(params, i)
		if !ok {
			return blur()
		}
		switch {
		case p == 0:
			st, absolute = sgrDefault(), true
		case p == 1:
			set(attrBold, true)
		case p == 2:
			set(attrFaint, true)
		case p == 3:
			set(attrItalic, true)
		case p == 4:
			set(attrUnderline, true)
		case p == 5:
			set(attrBlink, true)
		case p == 7:
			set(attrReverse, true)
		case p == 8:
			set(attrConceal, true)
		case p == 9:
			set(attrStrike, true)
		case p == 22:
			set(attrBold, false)
			set(attrFaint, false)
		case p == 23:
			set(attrItalic, false)
		case p == 24:
			set(attrUnderline, false)
		case p == 25:
			set(attrBlink, false)
		case p == 27:
			set(attrReverse, false)
		case p == 28:
			set(attrConceal, false)
		case p == 29:
			set(attrStrike, false)
		case p >= 30 && p <= 37, p >= 90 && p <= 97:
			st.fg, st.fgKn = sgrColor{kind: colorBasic, a: uint8(p)}, true
		case p == 39:
			st.fg, st.fgKn = sgrColor{}, true
		case p >= 40 && p <= 47, p >= 100 && p <= 107:
			st.bg, st.bgKn = sgrColor{kind: colorBasic, a: uint8(p)}, true
		case p == 49:
			st.bg, st.bgKn = sgrColor{}, true
		case p == 38 || p == 48:
			col, cn, ok := extendedColor(params, next)
			if !ok {
				return blur()
			}
			next = cn
			if p == 38 {
				st.fg, st.fgKn = col, true
			} else {
				st.bg, st.bgKn = col, true
			}
		default:
			return blur()
		}
		pending = next > i && params[next-1] == ';'
		i = next
	}
	return st, absolute
}

func extendedColor(params string, i int) (sgrColor, int, bool) {
	read := func() (int, bool) {
		if i >= len(params) || params[i] < '0' || params[i] > '9' {
			return 0, false
		}
		v, n, ok := sgrParam(params, i)
		if !ok {
			return 0, false
		}
		i = n
		return v, true
	}
	mode, ok := read()
	if !ok {
		return sgrColor{}, i, false
	}
	readByte := func() (uint8, bool) {
		v, ok := read()
		if !ok || v > 255 {
			return 0, false
		}
		return uint8(v), true
	}
	switch mode {
	case 5:
		n, ok := readByte()
		if !ok {
			return sgrColor{}, i, false
		}
		return sgrColor{kind: color256, a: n}, i, true
	case 2:
		r, ok1 := readByte()
		g, ok2 := readByte()
		b, ok3 := readByte()
		if !ok1 || !ok2 || !ok3 {
			return sgrColor{}, i, false
		}
		return sgrColor{kind: colorRGB, a: r, b: g, c: b}, i, true
	}
	return sgrColor{}, i, false
}

type sgrSeq struct {
	start, end int32
	st         sgrState
	absolute   bool
}

var sgrCollapse = collapseSGR

func collapseSGR(s string) string {
	if strings.IndexByte(s, 0x1b) < 0 {
		return s
	}
	if len(s) > math.MaxInt32 {
		return s
	}
	if !utf8.ValidString(s) {
		return s
	}
	var c sgrCollapser
	c.s = s
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			c.flush()
			next := strings.IndexByte(s[i:], 0x1b)
			if next < 0 {
				break
			}
			i += next
			continue
		}
		end, kind := classifyEsc(s, i)
		switch kind {
		case escSGR:
			st, absolute := applySGRParams(c.pend, s[i+2:end-1], &c.tok)
			c.pend = st
			c.push(sgrSeq{start: int32(i), end: int32(end), st: st, absolute: absolute})
		case escNeutral:
			c.flush()
		default:
			c.flush()
			c.tok++
			c.emitted = sgrState{opaque: c.tok}
			c.pend = c.emitted
		}
		i = end
	}
	c.flush()
	if !c.dropped {
		return s
	}
	return string(append(c.out, s[c.copied:]...))
}

type sgrCollapser struct {
	s       string
	out     []byte
	copied  int
	dropped bool
	emitted sgrState
	pend    sgrState
	run     [24]sgrSeq
	runN    int
	tok     uint32
}

func (c *sgrCollapser) push(seq sgrSeq) {
	if c.runN == len(c.run) {
		c.flush()
	}
	c.run[c.runN] = seq
	c.runN++
}

func (c *sgrCollapser) drop(k int) {
	if c.out == nil {
		c.out = make([]byte, 0, len(c.s))
	}
	c.out = append(c.out, c.s[c.copied:int(c.run[k].start)]...)
	c.copied = int(c.run[k].end)
	c.dropped = true
}

func (c *sgrCollapser) flush() {
	run := c.run[:c.runN]
	if len(run) == 0 {
		return
	}
	c.runN = 0
	final := run[len(run)-1].st

	if c.emitted.equal(final) {
		for k := range run {
			c.drop(k)
		}
		c.pend = c.emitted
		return
	}
	start := 0
	for k := len(run) - 1; k >= 0; k-- {
		if run[k].absolute {
			start = k
			break
		}
	}
	for k := 0; k < start; k++ {
		c.drop(k)
	}
	cur := c.emitted
	for k := start; k < len(run); k++ {
		if cur.equal(run[k].st) {
			c.drop(k)
			continue
		}
		cur = run[k].st
	}
	c.emitted, c.pend = final, final
}
