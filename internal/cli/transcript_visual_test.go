package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/handle"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/rpc"
	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/internal/render"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk/aria"
)

func visualFixture(t *testing.T) (*transcript, *ldrender.FakeTerminal) {
	t.Helper()
	ft := ldrender.NewFakeTerminal(60, 16)
	client := aria.NewClient()
	client.Apply(aria.Page{Parts: []aria.TurnPart{{Turn: aria.Turn{
		ID: 1, Sealed: true, Inquiry: "the question", Nodes: []livedoc.Node{
			{Type: livedoc.NodeProse, Markdown: "alpha bravo charlie\n\ndelta echo foxtrot"},
			{Type: livedoc.NodeTool, Name: "bash", Status: livedoc.StatusOK, Output: "one\ntwo"},
			{Type: livedoc.NodeProse, Markdown: "golf hotel india"},
		},
	}}}}, aria.Notify)
	tr := newTranscript(ft, 60, 16, ldrender.NodeText{}, client, "aria1234", time.Now())
	tr.enter()
	tr.render()
	return tr, ft
}

func TestVisual_FirstPressIsACursorWithNoHighlight(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('v')
	if !tr.visual.active() || tr.visual.highlighted() || tr.mode() != modeVisual {
		t.Fatalf("v: active=%v highlighted=%v mode=%v", tr.visual.active(), tr.visual.highlighted(), tr.mode())
	}
	if tr.visualText() != "" {
		t.Fatal("a cursor with no highlight has text")
	}
	line0, _ := tr.visualCursorLine()
	tr.key('k')
	tr.key('k')
	line1, _ := tr.visualCursorLine()
	if line1 >= line0 {
		t.Fatalf("two k did not move the cursor up: %d -> %d", line0, line1)
	}
	tr.key('z')
	if tr.mode() != modeVisual {
		t.Fatal("an unbound letter left visual mode")
	}
	tr.key(0x1b)
	if tr.visual.active() || tr.mode() != modeTranscript {
		t.Fatalf("Esc did not leave: %+v", tr.visual)
	}
}

func TestVisual_CursorSeed(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('v')
	if got := tr.visual.cursor.ref.index; got != 2 {
		t.Fatalf("with nothing selected the cursor seeded on node %d, want the last node (2)", got)
	}
	if tr.visual.cursor.row != 0 {
		t.Fatalf("seeded on row %d of the node, want its first", tr.visual.cursor.row)
	}
	tr.key(0x1b)
	tr.key(0x0e)
	tr.key(0x0e)
	want := tr.selection.focus.nodeRef
	tr.key('v')
	if tr.visual.cursor.ref != want || tr.visual.cursor.row != 0 {
		t.Fatalf("with node %+v selected the cursor seeded at %+v", want, tr.visual.cursor)
	}
	if tr.selection.active {
		t.Fatal("entering visual mode left the node selection up")
	}
}

func TestVisual_SecondPressAnchorsThirdDrops(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('v')
	tr.key('v')
	if !tr.visual.highlighted() || tr.visual.kind != visualChar {
		t.Fatalf("second v did not anchor a char highlight: %+v", tr.visual)
	}
	if tr.visual.anchor != tr.visual.cursor {
		t.Fatal("the anchor is not at the cursor")
	}
	tr.key('l')
	tr.key('l')
	if got := len([]rune(tr.visualText())); got != 3 {
		t.Fatalf("anchor plus two l covers %d runes, want 3 (%q)", got, tr.visualText())
	}
	tr.key('V')
	if tr.visual.kind != visualLine {
		t.Fatal("V did not switch the highlight to line-wise")
	}
	tr.key('V')
	if tr.visual.highlighted() || !tr.visual.active() {
		t.Fatalf("V again did not drop the highlight and keep the cursor: %+v", tr.visual)
	}
	tr.key('v')
	tr.key('v')
	if !tr.visual.active() || tr.visual.highlighted() {
		t.Fatalf("v v from a bare cursor anchors then drops, keeping the cursor: %+v", tr.visual)
	}
}

func TestVisual_CursorCrossesBoundaries(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('v')
	seen := map[nodeRef]bool{}
	for i := 0; i < 30; i++ {
		seen[tr.visual.cursor.ref] = true
		line, _ := tr.visualCursorLine()
		if _, ok := tr.visualPointAt(line, 0); !ok {
			t.Fatalf("the cursor stands on a chrome row (%d)", line)
		}
		tr.key('k')
	}
	if len(seen) < 3 {
		t.Fatalf("k walked through %d nodes, want the prose, the tool and the question", len(seen))
	}
	tr.key('g')
	tr.key('g')
	for range 200 {
		tr.key('l')
	}
	line, _ := tr.visualCursorLine()
	w := len([]rune(strings.TrimRight(render.StripEscapes(tr.lineText(line)), " ")))
	if tr.visual.cursor.col >= w+1 {
		t.Fatalf("col %d ran past the row's width %d", tr.visual.cursor.col, w)
	}
}

// Paint happens at decoration time over cached rows, cursor on top of wash.
func TestVisual_PaintCursorAndWash(t *testing.T) {
	defer term.SetColorMode(term.ColorAlways)()
	t.Setenv("COLORTERM", "truecolor")
	tr, _ := visualFixture(t)
	wash, cur := term.SelectWash(), term.Cursor()
	count := func(needle string) int {
		n := 0
		for _, row := range tr.window(0, tr.index.total, nil) {
			n += strings.Count(row, needle)
		}
		return n
	}
	tr.key('v')
	if count(cur) != 1 || count(wash) != 0 {
		t.Fatalf("cursor only: %d cursor cells, %d wash runs", count(cur), count(wash))
	}
	tr.key('v')
	tr.key('l')
	tr.key('l')
	if count(cur) != 1 || count(wash) < 1 {
		t.Fatalf("char highlight: %d cursor cells, %d wash runs", count(cur), count(wash))
	}
	tr.key('V')
	tr.key('k')
	rowsWashed := 0
	for _, row := range tr.window(0, tr.index.total, nil) {
		if strings.Contains(row, wash) {
			rowsWashed++
		}
	}
	// A line-wise highlight washes the blank between nodes too, as vim does.
	span := tr.visualSpan()
	if want := span.hiLine - span.loLine + 1; rowsWashed != want || want < 2 {
		t.Fatalf("line highlight over lines %d..%d washed %d rows", span.loLine, span.hiLine, rowsWashed)
	}
	at := tr.visual.cursor
	tr.key(0x1b)
	if count(cur) != 1 || count(wash) != 0 || !tr.visual.active() || tr.visual.cursor != at {
		t.Fatalf("Esc over a highlight must drop only the highlight: %d cursor cells, %d wash runs, on=%v, cursor moved=%v",
			count(cur), count(wash), tr.visual.active(), tr.visual.cursor != at)
	}
	tr.key(0x1b)
	if count(cur) != 0 || count(wash) != 0 {
		t.Fatal("Esc left paint behind")
	}
	for _, c := range tr.rowCache {
		for _, r := range c.rows {
			if strings.Contains(r.text, wash) || strings.Contains(r.text, cur) {
				t.Fatalf("paint was baked into the row cache: %q", r.text)
			}
		}
	}
}

func TestVisual_DropsNodeSelectionAndViceVersa(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key(0x0e)
	if !tr.selection.active {
		t.Fatal("fixture: ^N did not select a node")
	}
	tr.key('V')
	if tr.selection.active || !tr.visual.active() {
		t.Fatalf("V left the node selection up: sel=%v vis=%v", tr.selection.active, tr.visual.active())
	}
}

func TestVisual_ColonPreloadsTheRangeOnlyWhenHighlighted(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('V')
	tr.key(':')
	if tr.mode() != modeBox || tr.cmdline.String() != "" {
		t.Fatalf("':' with a bare cursor: mode=%v box=%q", tr.mode(), tr.cmdline.String())
	}
	tr.key(0x1b)
	tr.key('V')
	tr.key(':')
	if got := tr.cmdline.String(); got != visualRangePlaceholder {
		t.Fatalf("box holds %q, want %q", got, visualRangePlaceholder)
	}
	if !tr.visual.highlighted() {
		t.Fatal("opening the box dropped the highlight it was opened for")
	}
}

func TestWashColumns(t *testing.T) {
	defer term.SetColorMode(term.ColorAlways)()
	t.Setenv("COLORTERM", "truecolor")
	bg, reset := term.SelectWash(), "\x1b[0m"
	cases := []struct {
		row, want string
		from, to  int
	}{
		{"abcdef", "ab" + bg + "cd" + reset + "ef", 2, 4},
		{"ab", bg + "ab  " + reset, 0, 4},
		// every escape inside re-arms the wash
		{"a\x1b[1mb\x1b[0mc", bg + "a\x1b[1m" + bg + "b\x1b[0m" + bg + "c" + reset, 0, 3},
		{"abc", "abc", 3, 3},
		{"日本", bg + "日" + reset + "本", 0, 2},
	}
	for _, c := range cases {
		if got := washColumns(c.row, c.from, c.to); got != c.want {
			t.Errorf("washColumns(%q, %d, %d)\n got %q\nwant %q", c.row, c.from, c.to, got, c.want)
		}
	}
}

func TestSliceColumns(t *testing.T) {
	cases := []struct {
		s, want  string
		from, to int
	}{
		{"abcdef", "cd", 2, 4},
		{"abc", "abc", 0, 10},
		{"abc", "", 5, 9},
		{"日本語", "本", 2, 4},
	}
	for _, c := range cases {
		if got := sliceColumns(c.s, c.from, c.to); got != c.want {
			t.Errorf("sliceColumns(%q, %d, %d) = %q, want %q", c.s, c.from, c.to, got, c.want)
		}
	}
}

func TestVisual_YankCopiesTheVisibleText(t *testing.T) {
	p := newInputProbe(t, true)
	p.in.consume([]byte("V"))
	p.in.consume([]byte("y"))
	settleProbe(t, p)
	if clip, _ := p.tc.clipboard.Load().(string); clip != "" {
		t.Fatalf("y with no highlight put %q on the clipboard", clip)
	}
	p.in.consume([]byte("V"))
	p.in.consume([]byte("k"))
	p.in.consume([]byte("y"))
	settleProbe(t, p)
	clip, _ := p.tc.clipboard.Load().(string)
	if clip == "" || !strings.Contains(clip, "\n") {
		t.Fatalf("y over a two-row line highlight put %q on the clipboard", clip)
	}
	if !p.lt.tr.visual.highlighted() {
		t.Fatal("y dropped the highlight")
	}
}

func TestVisual_YankCoordinate(t *testing.T) {
	p := newInputProbe(t, true)
	p.in.consume([]byte("V"))
	p.in.consume([]byte("V"))
	p.in.consume([]byte("Y"))
	settleProbe(t, p)
	clip, _ := p.tc.clipboard.Load().(string)
	// The fixture's nodes carry no Src, so Y must refuse.
	if clip != "" {
		t.Fatalf("Y over a node with no coordinate put %q on the clipboard", clip)
	}
	note := p.lt.tr.status.noticeText()
	if !strings.Contains(note, "coordinate") {
		t.Fatalf("no refusal shown: %q", note)
	}
}

func TestVisual_CursorInsideWashRestoresIt(t *testing.T) {
	defer term.SetColorMode(term.ColorAlways)()
	t.Setenv("COLORTERM", "truecolor")
	wash, cur := term.SelectWash(), term.Cursor()
	got := cursorCell(wash+"abcdef\x1b[0m", 2, wash, 6)
	want := wash + "ab" + cur + "c" + "\x1b[0m" + wash + "def\x1b[0m"
	if got != want {
		t.Fatalf("cursorCell inside a wash\n got %q\nwant %q", got, want)
	}
}

// Closing a wash or cursor must restore the row's own rendition, not reset.
func TestVisual_PaintRestoresTheRowsOwnRendition(t *testing.T) {
	defer term.SetColorMode(term.ColorAlways)()
	t.Setenv("COLORTERM", "truecolor")
	const red = "\x1b[38;2;200;0;0m"
	row := red + "abcdef\x1b[0m"

	cells := func(painted string) []vtCell {
		v := newVT(10, 1)
		v.Write([]byte("\x1b[1;1H"))
		v.Write([]byte(painted))
		return v.cells[0]
	}
	base := cells(row)
	got := cells(washColumns(row, 1, 3))
	for c := range 6 {
		if c >= 1 && c < 3 {
			continue
		}
		if got[c].s.fg != base[c].s.fg {
			t.Fatalf("col %d outside the wash lost its colour: %q, want %q\n%q",
				c, got[c].s.fg, base[c].s.fg, washColumns(row, 1, 3))
		}
	}
	got = cells(cursorCell(row, 2, "", 0))
	for c := range 6 {
		if c == 2 {
			continue
		}
		if got[c].s.fg != base[c].s.fg {
			t.Fatalf("col %d beside the cursor lost its colour: %q, want %q",
				c, got[c].s.fg, base[c].s.fg)
		}
	}
}

func TestVisual_EnterPointsThenEExpands(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.key('v')
	stepTo(t, tr, "one")
	want := tr.visual.cursor.ref
	tr.key('e')
	if !tr.visual.active() {
		t.Fatal("e in visual mode must stay a motion")
	}
	tr.key(0x0d)
	if tr.visual.active() {
		t.Fatal("Enter left the cursor up")
	}
	if !tr.selection.active || tr.selection.focus.nodeRef != blockOf(want) {
		t.Fatalf("Enter selected %+v, want the node under the cursor %+v", tr.selection.focus.nodeRef, want)
	}
	tr.key('e')
	if !tr.expanded[blockOf(want)] {
		t.Fatal("e after Enter did not expand the tool")
	}
}

func TestVisual_AttendsTheWordUnderTheCursor(t *testing.T) {
	tr, _ := visualFixture(t)
	var attended, opened []string
	tr.attendAria = func(id string) { attended = append(attended, id) }
	tr.openPath = func(p string) { opened = append(opened, p) }
	tr.key('v')
	stepTo(t, tr, "alpha")
	tr.key('^')
	tr.key('a')
	if len(attended) != 0 || len(opened) != 1 || opened[0] != "alpha" {
		t.Fatalf("a on a plain word: attended %v, opened %v", attended, opened)
	}
	tr.openPath = nil
	tr.key('a')
	if note := tr.status.noticeText(); !strings.Contains(note, "not an aria id") {
		t.Fatalf("with no path hook the reader is not told: %q", note)
	}
}

func TestVisual_RepeatSearchLandsTheCursor(t *testing.T) {
	tr, _ := visualFixture(t)
	tr.matchQuery = "hotel"
	tr.key('n')
	if !tr.visual.on {
		t.Fatal("n did not put the cursor up")
	}
	if got := cursorWord(t, tr); got != "hotel" {
		t.Fatalf("the cursor landed on %q, want hotel", got)
	}
}

// Every id shape the CLI prints must be attendable from the pager: an old
// 8-hex id, a new 32-hex id, the short form ShortIDs shows for either, the
// word handle in any of its spellings, a node-qualified ref and a form.
// Deriving the cases from ShortIDs and ariaName means a change to either
// fails here instead of silently opening the name as a path.
func TestVisual_EveryPrintedIDShapeIsAnAriaID(t *testing.T) {
	old, fresh := "a5647bfb", "a5647bfbc216b8a09ffea9586393c289"
	sibling := "3f9e01c2d4b5a6978877665544332211"
	var cases []string
	for _, short := range rpc.ShortIDs([]string{old, fresh, sibling}) {
		cases = append(cases, short)
	}
	cases = append(cases, old, fresh, sibling, "spain2/"+fresh, "5f1c0e2a/"+old, "@f062f8d7", "@"+fresh,
		ariaName(fresh), ariaName(old), ariaName("@"+fresh), handle.Words(old, 3), "spain2/"+ariaName(fresh))
	for _, s := range cases {
		if !looksLikeAriaID(s) {
			t.Errorf("%q is a printed aria id but the pager would not attend it", s)
		}
	}
	for _, s := range []string{"alpha", "cafe", "a5647bfz", "path/to/file", "~/dev/figaro", "a5647bfb.go", "el-vigia", "well-known"} {
		if looksLikeAriaID(s) {
			t.Errorf("%q is not an aria id but the pager would attend it", s)
		}
	}
}

func TestVisual_AttendsANewLongIDUnderTheCursor(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	ft := ldrender.NewFakeTerminal(60, 16)
	client := aria.NewClient()
	client.Apply(aria.Page{Parts: []aria.TurnPart{{Turn: aria.Turn{
		ID: 1, Sealed: true, Inquiry: "the question", Nodes: []livedoc.Node{
			{Type: livedoc.NodeProse, Markdown: "minted " + id + " just now"},
		},
	}}}}, aria.Notify)
	tr := newTranscript(ft, 60, 16, ldrender.NodeText{}, client, "aria1234", time.Now())
	tr.enter()
	tr.render()
	var attended, opened []string
	tr.visit = func(a ariaVisit) { attended = append(attended, a.spec) }
	tr.openPath = func(p string) { opened = append(opened, p) }
	tr.key('v')
	stepTo(t, tr, id)
	tr.key('^')
	tr.key('w')
	tr.key('a')
	if len(attended) != 1 || attended[0] != id || len(opened) != 0 {
		t.Fatalf("a on a 32-hex id: attended %v, opened %v", attended, opened)
	}
}
