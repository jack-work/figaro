package cli

import (
	"os"
	"strings"
	"unicode/utf8"

	"github.com/jack-work/figaro/internal/mark"
	"github.com/mattn/go-runewidth"
)

const sgrStyleMax = 8

type sgrStyle struct {
	parts [sgrStyleMax]string
	invis [sgrStyleMax]bool
	n     int
	over  bool

	memoParams string
	memoInvis  bool
	memoValid  bool
}

func (s *sgrStyle) invisibleOn(params string) bool {
	if s.memoValid && s.memoParams == params {
		return s.memoInvis
	}
	inv := paramsInvisibleOnSpace(params)
	s.memoParams, s.memoInvis, s.memoValid = params, inv, true
	return inv
}

func (s *sgrStyle) reset() { s.n = 0 }

func (s *sgrStyle) apply(params string) {
	if params == "" || params == "0" {
		s.reset()
		return
	}
	if strings.HasPrefix(params, "0;") {
		s.reset()
	}
	for i := 0; i < s.n; i++ {
		if s.parts[i] == params {
			inv := s.invis[i]
			copy(s.parts[i:], s.parts[i+1:s.n])
			copy(s.invis[i:], s.invis[i+1:s.n])
			s.parts[s.n-1], s.invis[s.n-1] = params, inv
			return
		}
	}
	if s.n == sgrStyleMax {
		s.over = true
		return
	}
	s.parts[s.n] = params
	s.invis[s.n] = s.invisibleOn(params)
	s.n++
}

func (s *sgrStyle) equal(o *sgrStyle) bool {
	if s.n != o.n {
		return false
	}
	for i := 0; i < s.n; i++ {
		if s.parts[i] != o.parts[i] {
			return false
		}
	}
	return true
}

func (s *sgrStyle) adopt(o *sgrStyle) {
	s.parts, s.invis, s.n = o.parts, o.invis, o.n
}

func (s *sgrStyle) spaceInvisible() bool {
	for i := 0; i < s.n; i++ {
		if !s.invis[i] {
			return false
		}
	}
	return true
}

func paramsInvisibleOnSpace(params string) bool {
	for params != "" {
		var field string
		field, params = cutSGRField(params)
		n, ok := atoiSmall(field)
		if !ok {
			return false
		}
		switch {
		case n == 0, n == 1, n == 2, n == 3, n == 5, n == 6, n == 8:
		case n == 22, n == 23, n == 25, n == 26, n == 28:
		case n == 39:
		case n >= 30 && n <= 37, n >= 90 && n <= 97:
		case n == 38:
			var sel string
			sel, params = cutSGRField(params)
			skip := 0
			switch sel {
			case "5":
				skip = 1
			case "2":
				skip = 3
			}
			for ; skip > 0 && params != ""; skip-- {
				_, params = cutSGRField(params)
			}
		default:
			return false
		}
	}
	return true
}

func cutSGRField(params string) (field, rest string) {
	field = params
	if i := strings.IndexByte(params, ';'); i >= 0 {
		field, rest = params[:i], params[i+1:]
	}
	if i := strings.IndexByte(field, ':'); i >= 0 {
		field = field[:i]
	}
	return field, rest
}

func atoiSmall(s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
		if n > 1<<16 {
			return 0, false
		}
	}
	return n, true
}

func (s *sgrStyle) writeTransition(dst []byte, from *sgrStyle) []byte {
	start := 0
	if s.n >= from.n {
		shared := true
		for i := 0; i < from.n; i++ {
			if from.parts[i] != s.parts[i] {
				shared = false
				break
			}
		}
		if shared {
			start = from.n
		}
	}
	if start == 0 && from.n > 0 {
		dst = append(dst, "\x1b[0m"...)
	}
	for i := start; i < s.n; i++ {
		dst = append(dst, "\x1b["...)
		dst = append(dst, s.parts[i]...)
		dst = append(dst, 'm')
	}
	return dst
}

func sgrParams(seq string) (string, bool) {
	if len(seq) < 3 || seq[0] != '\x1b' || seq[1] != '[' || seq[len(seq)-1] != 'm' {
		return "", false
	}
	params := seq[2 : len(seq)-1]
	for i := 0; i < len(params); i++ {
		if c := params[i]; (c < '0' || c > '9') && c != ';' && c != ':' {
			return "", false
		}
	}
	return params, true
}

func compactRow(dst []byte, row string) []byte {
	return compactRowFrom(dst, row, sgrStyle{})
}

func compactRowFrom(dst []byte, row string, pending sgrStyle) []byte {
	if pending.n == 0 && !strings.ContainsRune(row, '\x1b') {
		return append(dst, trimTrailingSpaces(row)...)
	}
	start := len(dst)
	visible := len(dst)
	entry := pending
	var emitted sgrStyle
	for i := 0; i < len(row); {
		if row[i] == '\x1b' {
			j := skipANSI(row, i)
			params, ok := sgrParams(row[i:j])
			if !ok {
				return verbatimRow(dst[:start], row, &entry)
			}
			pending.apply(params)
			if pending.over {
				return verbatimRow(dst[:start], row, &entry)
			}
			i = j
			continue
		}
		j := i
		for j < len(row) && row[j] != '\x1b' {
			j++
		}
		text := row[i:j]
		i = j
		trailing := len(text) - len(trimTrailingSpaces(text))
		if trailing == len(text) && pending.spaceInvisible() && emitted.spaceInvisible() {
			dst = append(dst, text...)
			continue
		}
		if !pending.equal(&emitted) {
			dst = pending.writeTransition(dst, &emitted)
			emitted.adopt(&pending)
		}
		dst = append(dst, text...)
		if emitted.spaceInvisible() {
			visible = len(dst) - trailing
		} else {
			visible = len(dst)
		}
	}
	dst = dst[:visible]
	if emitted.n > 0 {
		dst = append(dst, "\x1b[0m"...)
	}
	return dst
}

func verbatimRow(dst []byte, row string, entry *sgrStyle) []byte {
	if entry.n > 0 {
		dst = entry.writeTransition(dst, &sgrStyle{})
	}
	dst = append(dst, row...)
	if entry.n > 0 || (!strings.HasSuffix(row, "\x1b[0m") && !strings.HasSuffix(row, "\x1b[m")) {
		dst = append(dst, "\x1b[0m"...)
	}
	return dst
}

func trimTrailingSpaces(s string) string {
	n := len(s)
	for n > 0 && s[n-1] == ' ' {
		n--
	}
	return s[:n]
}

const (
	maxScrollShift = 32
	minScrollRun   = 4
	scrollCost     = 24
)

type scrollPlan struct {
	n        int
	top, bot int
}

var transcriptScrollRegions = os.Getenv("FIGARO_NO_SCROLL_REGION") == ""

func rowKey(s string) uint32 {
	n := len(s)
	if n == 0 {
		return 0
	}
	h := uint32(n) * 2654435761
	h ^= uint32(s[0]) * 40503
	h ^= uint32(s[n-1]) * 2246822519
	h ^= uint32(s[n/2]) * 3266489917
	h ^= uint32(s[n/4]) * 668265263
	return h
}

func (t *transcript) planScroll(screen []string) (scrollPlan, bool) {
	prev := t.prev
	h := len(screen)
	if !transcriptScrollRegions || h < minScrollRun*2 || len(prev) != h {
		return scrollPlan{}, false
	}
	t.keysNew = growUint32(t.keysNew, h)
	t.keysOld = growUint32(t.keysOld, h)
	changed := 0
	for r := 0; r < h; r++ {
		t.keysNew[r] = rowKey(screen[r])
		t.keysOld[r] = rowKey(prev[r])
		if screen[r] != prev[r] {
			changed++
		}
	}
	if changed < minScrollRun {
		return scrollPlan{}, false
	}

	bestN, bestLen, bestAt := 0, 0, 0
	limit := min(maxScrollShift, h-1)
	for s := -limit; s <= limit; s++ {
		if s == 0 {
			continue
		}
		run := 0
		lo, hi := max(0, -s), min(h, h-s)
		for r := lo; r < hi; r++ {
			if t.keysNew[r] == t.keysOld[r+s] {
				run++
				if run > bestLen && run > abs(s) {
					bestLen, bestN, bestAt = run, s, r-run+1
				}
			} else {
				run = 0
			}
		}
	}
	if bestLen < minScrollRun {
		return scrollPlan{}, false
	}

	a, b := bestAt, bestAt+bestLen-1
	for a <= b && screen[a] != prev[a+bestN] {
		a++
	}
	for b >= a && screen[b] != prev[b+bestN] {
		b--
	}
	if b-a+1 < minScrollRun {
		return scrollPlan{}, false
	}
	plan := scrollPlan{n: bestN, top: min(a, a+bestN), bot: max(b, b+bestN)}
	if plan.top < 0 || plan.bot >= h || plan.top >= plan.bot {
		return scrollPlan{}, false
	}

	t.predBuf = growStrings(t.predBuf, h)
	copy(t.predBuf, prev)
	for r := plan.top; r <= plan.bot; r++ {
		src := r + plan.n
		if src < plan.top || src > plan.bot {
			t.predBuf[r] = ""
		} else {
			t.predBuf[r] = prev[src]
		}
	}
	saved, extra := 0, 0
	for r := 0; r < h; r++ {
		wasDirty, nowDirty := screen[r] != prev[r], screen[r] != t.predBuf[r]
		switch {
		case wasDirty && !nowDirty:
			saved += len(screen[r]) + 8
		case !wasDirty && nowDirty:
			extra += len(screen[r]) + 8
		}
	}
	if saved <= extra+scrollCost {
		return scrollPlan{}, false
	}
	return plan, true
}

func appendScroll(dst []byte, p scrollPlan) []byte {
	dst = append(dst, '\x1b', '[')
	dst = appendUint(dst, p.top+1)
	dst = append(dst, ';')
	dst = appendUint(dst, p.bot+1)
	dst = append(dst, 'r', '\x1b', '[')
	if p.n > 0 {
		dst = appendUint(dst, p.n)
		dst = append(dst, 'S')
	} else {
		dst = appendUint(dst, -p.n)
		dst = append(dst, 'T')
	}
	return append(dst, '\x1b', '[', 'r')
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func growUint32(s []uint32, n int) []uint32 {
	if cap(s) < n {
		return make([]uint32, n)
	}
	return s[:n]
}

func growStrings(s []string, n int) []string {
	if cap(s) < n {
		return make([]string, n)
	}
	return s[:n]
}

const minPrefixColumns = 32

func commonRowPrefix(old, new string) (idx, col int, st sgrStyle, ok bool) {
	i := 0
	for i < len(old) && i < len(new) {
		if new[i] == '\x1b' {
			j := skipANSI(new, i)
			if j > len(old) || old[i:j] != new[i:j] {
				break
			}
			params, isSGR := sgrParams(new[i:j])
			if !isSGR {
				return 0, 0, st, false
			}
			st.apply(params)
			if st.over {
				return 0, 0, st, false
			}
			i = j
			continue
		}
		r, size := utf8.DecodeRuneInString(new[i:])
		if size == 0 || (r == utf8.RuneError && size == 1) {
			return 0, 0, st, false
		}
		if i+size > len(old) || old[i:i+size] != new[i:i+size] {
			break
		}
		if runewidth.RuneWidth(r) != 1 {
			return 0, 0, st, false
		}
		col++
		i += size
	}
	if col < minPrefixColumns || (i == len(new) && i == len(old)) {
		return 0, 0, st, false
	}
	return i, col, st, true
}

func appendRowUpdate(dst []byte, screenRow, screenW int, old, row string) []byte {
	if idx, col, st, ok := commonRowPrefix(old, row); ok {
		dst = appendCUPCol(dst, screenRow+1, col+1)
		text := len(dst)
		dst = compactRowFrom(dst, row[idx:], st)
		return appendRowTailErase(dst, screenRow, screenW, col, text)
	}
	dst = appendCUP(dst, screenRow+1)
	text := len(dst)
	dst = compactRow(dst, row)
	return appendRowTailErase(dst, screenRow, screenW, 0, text)
}

func appendRowTailErase(dst []byte, screenRow, screenW, startCol, textStart int) []byte {
	if startCol+(len(dst)-textStart) < screenW {
		return append(dst, "\x1b[K"...)
	}
	cols := startCol + displayWidthBytesUpTo(dst[textStart:], screenW-startCol)
	if cols >= screenW {
		return dst
	}
	dst = appendCUPCol(dst, screenRow+1, cols+1)
	return append(dst, "\x1b[K"...)
}

func appendCUPCol(dst []byte, row, col int) []byte {
	if col == 1 {
		return appendCUP(dst, row)
	}
	dst = append(dst, '\x1b', '[')
	dst = appendUint(dst, row)
	dst = append(dst, ';')
	dst = appendUint(dst, col)
	return append(dst, 'H')
}

func (t *transcript) paint(screen []string) {
	buf := append(t.paintBuf[:0], t.prefix...)
	if t.altPending && t.prefix != "" {
		t.altOn, t.altPending = true, false
	}
	t.prefix = ""
	buf = append(buf, "\x1b[?2026h"...)
	quiet := len(buf)
	base := t.prev
	full := base == nil
	if !full && !t.trustScreen && t.resyncDue() {
		full = !screensEqual(screen, base)
	}
	t.trustScreen = false
	if full {
		base = nil
		if t.now == nil {
			t.now = clk.Now
		}
		t.lastFull = t.now()
	} else if plan, ok := t.planScroll(screen); ok {
		buf = appendScroll(buf, plan)
		base = t.predBuf
	}
	for r := 0; r < len(screen); r++ {
		if r < len(base) && screen[r] == base[r] {
			continue
		}
		var old string
		if r < len(base) {
			old = base[r]
		}
		buf = appendRowUpdate(buf, r, t.w, old, screen[r])
	}
	if len(buf) == quiet {
		t.paintBuf = buf[:0]
		t.screenSpare, t.prev = t.prev, screen
		t.answerKeys()
		mark.Mark("frame.quiet", "aria", t.subjectID())
		return
	}
	buf = append(buf, "\x1b[?2026l"...)
	_, _ = t.out.Write(buf)
	t.answerKeys()
	t.paintBuf = buf
	t.screenSpare, t.prev = t.prev, screen
	submitPainted(t.subjectID())
	if mark.Enabled() {
		mark.Mark("frame", "aria", t.subjectID(), "bytes", len(buf), "full", full,
			"content", t.index.total > 0, "tail", t.follow, "rows", len(screen))
	}
}

func appendCUP(dst []byte, row int) []byte {
	dst = append(dst, '\x1b', '[')
	dst = appendUint(dst, row)
	return append(dst, ';', '1', 'H')
}

func appendUint(dst []byte, n int) []byte {
	if n < 0 {
		n = 0
	}
	if n >= 10 {
		dst = appendUint(dst, n/10)
	}
	return append(dst, byte('0'+n%10))
}
