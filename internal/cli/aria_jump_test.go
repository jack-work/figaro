package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/sdk/aria"
)

func TestAriaTurnRef_Shapes(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	for _, c := range []struct {
		text, id string
		turn     int
		node     int
	}{
		{id + ":12", id, 12, 0},
		{"a5647bfb:3", "a5647bfb", 3, 0},
		{"@f062f8d7:7", "@f062f8d7", 7, 0},
		{"spain2/" + id + ":4", "spain2/" + id, 4, 0},
		{id + ":5.2", id, 5, 2},
	} {
		got, tg, why, ok := ariaTurnRef(c.text)
		if !ok || why != "" || got != c.id || tg.turn != c.turn || tg.node != c.node {
			t.Errorf("%q: got %q %+v why=%q ok=%v, want %q turn %d node %d", c.text, got, tg, why, ok, c.id, c.turn, c.node)
		}
	}
}

func TestAriaTurnRef_LookalikesAreNotRefs(t *testing.T) {
	for _, s := range []string{"10:30", "file.go:12", "internal/cli/command.go:329", "alpha:3", "a5647bfb", "a5647bfb:", "a5647bfb:head", ":12", "a5647bfb:x1"} {
		if _, _, why, ok := ariaTurnRef(s); ok || why != "" {
			t.Errorf("%q read as a turn ref (why=%q)", s, why)
		}
	}
}

func TestAriaTurnRef_TurnZeroOrNegativeIsSaidNotAttended(t *testing.T) {
	for _, s := range []string{"a5647bfb:0", "a5647bfb:-3", "a5647bfb:0.1"} {
		_, _, why, ok := ariaTurnRef(s)
		if ok || !strings.Contains(why, "turns start at 1") {
			t.Errorf("%q: ok=%v why=%q", s, ok, why)
		}
	}
}

func refFixture(t *testing.T, lines ...string) *transcript {
	t.Helper()
	ft := ldrender.NewFakeTerminal(60, 16)
	client := aria.NewClient()
	var nodes []livedoc.Node
	for _, l := range lines {
		nodes = append(nodes, livedoc.Node{Type: livedoc.NodeProse, Markdown: l + " cited"})
	}
	client.Apply(aria.Page{Parts: []aria.TurnPart{{Turn: aria.Turn{
		ID: 1, Sealed: true, Inquiry: "the question", Nodes: nodes,
	}}}}, aria.Notify)
	tr := newTranscript(ft, 60, 16, ldrender.NodeText{}, client, "aria1234", time.Now())
	tr.enter()
	tr.render()
	return tr
}

func pressAOn(t *testing.T, tr *transcript, word string) {
	t.Helper()
	tr.key('v')
	stepTo(t, tr, word)
	tr.key('^')
	tr.key('a')
}

func TestVisual_AttendsAnAriaTurnRefAtItsTurn(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	tr := refFixture(t, id+":9")
	var attended, opened []string
	var at jumpTarget
	tr.attendAria = func(id string) { attended = append(attended, "plain:"+id) }
	tr.visit = func(a ariaVisit) { attended, at = append(attended, a.spec), *a.at }
	tr.openPath = func(p string) { opened = append(opened, p) }
	pressAOn(t, tr, id)
	if len(attended) != 1 || attended[0] != id || at.turn != 9 || len(opened) != 0 {
		t.Fatalf("attended %v at %+v, opened %v", attended, at, opened)
	}
}

func TestVisual_LookalikesStayPathOpens(t *testing.T) {
	for _, s := range []string{"file.go:12", "10:30"} {
		tr := refFixture(t, s)
		var opened []string
		tr.visit = func(ariaVisit) { t.Fatalf("%s attended", s) }
		tr.attendAria = func(string) { t.Fatalf("%s attended", s) }
		tr.openPath = func(p string) { opened = append(opened, p) }
		pressAOn(t, tr, s)
		if len(opened) != 1 || opened[0] != s {
			t.Fatalf("%s: opened %v", s, opened)
		}
	}
}

func TestVisual_TurnZeroRefIsRefused(t *testing.T) {
	tr := refFixture(t, "a5647bfb:0")
	tr.visit = func(ariaVisit) { t.Fatal("turn 0 attended") }
	tr.attendAria = func(string) { t.Fatal("turn 0 attended") }
	tr.openPath = func(string) { t.Fatal("turn 0 opened as a path") }
	pressAOn(t, tr, "a5647bfb:0")
	if note := tr.status.noticeText(); !strings.Contains(note, "turns start at 1") {
		t.Fatalf("note %q", note)
	}
}

func TestFormLeaf_EnterOnARefAttendsAtItsTurn(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	var out countingWriter
	in, lt := navInput(t, &out, true)
	v := &formView{src: things("cite.x._.ref", `"`+id+`:4"`, "cite.x._.note", `"10:30"`), open: map[string]bool{}}
	var got string
	var at jumpTarget
	lt.tr.visit = func(a ariaVisit) { got, at = a.spec, *a.at }
	in.mu.Lock()
	lt.tr.showLivePit("form", v, false)
	for _, row := range []string{"cite", "cite.x", "cite.x._"} {
		v.Activate(row)
		v.Items(100)
	}
	lt.tr.pit.lines(100, 30)
	ok := lt.tr.pit.focus("cite.x._.note")
	in.mu.Unlock()
	if !ok {
		t.Fatalf("no note row in %v", drawnIDs(v))
	}
	in.consume([]byte("\r"))
	if got != "" {
		t.Fatalf("a time leaf attended %q", got)
	}
	in.mu.Lock()
	ok = lt.tr.pit.focus("cite.x._.ref")
	in.mu.Unlock()
	if !ok {
		t.Fatal("no ref row")
	}
	in.consume([]byte("\r"))
	if got != id || at.turn != 4 {
		t.Fatalf("Enter on a ref leaf attended %q at %+v", got, at)
	}
}

func TestFormLeaf_EnterOnAMountedRefAttendsAtItsTurn(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	f := newFakeMounts()
	f.forms["far/@things"] = things("items.a.ref", `"`+id+`:6"`)
	in, lt, v := mountedPit(t, f, "far")
	var got string
	var at jumpTarget
	lt.tr.visit = func(a ariaVisit) { got, at = a.spec, *a.at }
	in.mu.Lock()
	for _, row := range []string{"far\x1fitems.a"} {
		v.Activate(row)
		v.Items(100)
	}
	in.mu.Unlock()
	if !focusLocked(in, lt, "far\x1fitems.a.ref") {
		t.Fatalf("no mounted ref row in %v", drawnIDs(v))
	}
	in.consume([]byte("\r"))
	if got != id || at.turn != 6 {
		t.Fatalf("Enter on a mounted ref leaf attended %q at %+v", got, at)
	}
}

func TestLandOn_JumpsOnlyOnTheArrivedSubject(t *testing.T) {
	var out countingWriter
	in, lt := navInput(t, &out, true)
	before := lt.tr.offset
	if in.landOn("someone-else", jumpTarget{turn: 5}) {
		t.Fatal("jumped on a subject that is not on screen")
	}
	if lt.tr.offset != before || lt.tr.selection.active {
		t.Fatal("a refused jump moved the view")
	}
	if !in.landOn("aria0001", jumpTarget{turn: 39}) {
		t.Fatal("refused to jump on the subject on screen")
	}
	if !lt.tr.selection.active || lt.tr.selection.focus.nodeRef.turn != 39 {
		t.Fatalf("landed on %+v, want turn 39", lt.tr.selection.focus.nodeRef)
	}
}

func TestLandOn_ATurnNotYetHeldIsReadThenLanded(t *testing.T) {
	in, reader := travelFixture(t, 8, 64)
	if !in.landOn("travel", jumpTarget{turn: 1}) {
		t.Fatal("refused to jump on the subject on screen")
	}
	settle(t, in)
	assertInquiry(t, in, 1)
	if len(reader.calls) == 0 {
		t.Fatal("turn 1 was never read")
	}
}

func TestAriaTurnRef_ASentencePeriodIsNotPartOfTheRef(t *testing.T) {
	for _, s := range []string{"a5647bfb:3.", "a5647bfb:3!", "a5647bfb:3?"} {
		id, tg, why, ok := ariaTurnRef(s)
		if !ok || why != "" || id != "a5647bfb" || tg.turn != 3 || tg.hasNode {
			t.Errorf("%q: %q %+v why=%q ok=%v", s, id, tg, why, ok)
		}
	}
	if _, tg, _, ok := ariaTurnRef("a5647bfb:3.2."); !ok || tg.turn != 3 || tg.node != 2 {
		t.Errorf("a5647bfb:3.2. read as %+v ok=%v", tg, ok)
	}
}

func TestVisual_ABareIdGoesThroughTheVisitor(t *testing.T) {
	const id = "a5647bfbc216b8a09ffea9586393c289"
	tr := refFixture(t, id)
	var got []ariaVisit
	tr.visit = func(a ariaVisit) { got = append(got, a) }
	tr.attendAria = func(string) { t.Fatal("a bare id skipped the visitor") }
	pressAOn(t, tr, id)
	if len(got) != 1 || got[0].spec != id || got[0].at != nil || got[0].orElse.run == nil {
		t.Fatalf("visited %+v", got)
	}
	var opened []string
	got[0].orElse.run(&transcript{openPath: func(p string) { opened = append(opened, p) }})
	if len(opened) != 1 || opened[0] != id {
		t.Fatalf("the fallback opened %v, want the id as a path", opened)
	}
}

func TestFormLeaf_AValueIsTrimmed(t *testing.T) {
	v := &formView{src: things("ref", `" a5647bfb:4 "`), open: map[string]bool{}}
	v.Items(100)
	if s, ok := v.leafString("ref"); !ok || s != "a5647bfb:4" {
		t.Fatalf("leaf read %q ok=%v", s, ok)
	}
}

// A form value shaped like a ref that resolves to no aria gets the leaf's
// own Enter: it folds open, as any value does.
func TestFormLeaf_AnUnresolvedRefFallsBackToTheLeafsOwnEnter(t *testing.T) {
	for _, val := range []string{"4f3bf1df4:12", "foo-bar:3"} {
		var out countingWriter
		in, lt := navInput(t, &out, true)
		v := &formView{src: things("ref", `"`+val+`"`), open: map[string]bool{}}
		var got []ariaVisit
		lt.tr.visit = func(a ariaVisit) { got = append(got, a) }
		in.mu.Lock()
		lt.tr.showLivePit("form", v, false)
		v.Items(100)
		lt.tr.pit.lines(100, 30)
		ok := lt.tr.pit.focus("ref")
		in.mu.Unlock()
		if !ok {
			t.Fatalf("%s: no ref row in %v", val, drawnIDs(v))
		}
		in.consume([]byte("\r"))
		if len(got) != 1 || got[0].orElse.run == nil {
			t.Fatalf("%s: visited %+v, want one visit with a fallback", val, got)
		}
		if v.open["ref"] {
			t.Fatalf("%s: the leaf folded open before the visit failed", val)
		}
		if got[0].orElse.what != "Enter on ref" {
			t.Fatalf("%s: the fallback is named %q", val, got[0].orElse.what)
		}
		in.mu.Lock()
		got[0].orElse.run(lt.tr)
		in.mu.Unlock()
		if !v.open["ref"] {
			t.Fatalf("%s: the fallback did not run the leaf's own Enter", val)
		}
	}
}
