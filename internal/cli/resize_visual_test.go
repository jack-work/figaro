package cli

import (
	"testing"
	"time"

	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/sdk/aria"
)

func visualAtTheEnd(t *testing.T, w, h int) *transcript {
	t.Helper()
	client := aria.NewClient()
	applyTail(client, readBefore(tallHistory(6, 12), recentCursor, transcriptPageSize))
	tr := newTranscript(ldrender.NewFakeTerminal(w, h), w, h, ldrender.NodeText{}, client, "aria", time.Time{})
	tr.enter()
	tr.stopFollowing()
	tr.render()
	tr.key('v')
	if !tr.visual.active() {
		t.Fatal("fixture: v did not enter visual mode")
	}
	return tr
}

func cursorOnScreen(t *testing.T, tr *transcript) (line, top, bottom int, on bool) {
	t.Helper()
	line, ok := tr.visualCursorLine()
	if !ok {
		t.Fatal("fixture: the visual cursor has no line")
	}
	body, _ := tr.layout(len(tr.footLines()))
	top = tr.offset + tr.headRows()
	bottom = tr.offset + body - 1
	return line, top, bottom, line >= top && line <= bottom
}

func TestAVisualCursorNearTheTopStaysOnScreenWhenAPinnedViewShrinks(t *testing.T) {
	tr := visualAtTheEnd(t, 60, 20)
	for i := 0; i < 40; i++ {
		line, top, _, _ := cursorOnScreen(t, tr)
		if line <= top+2 {
			break
		}
		tr.key('k')
	}
	line, top, bottom, on := cursorOnScreen(t, tr)
	if !on || line > top+3 {
		t.Fatalf("fixture: want the cursor in the top rows of the window, line %d window %d-%d", line, top, bottom)
	}
	_, end := tr.layout(len(tr.footLines()))
	if tr.offset != end {
		t.Fatalf("fixture: want a view pinned to the end, offset %d end %d", tr.offset, end)
	}

	tr.resize(60, 12)

	line, top, bottom, on = cursorOnScreen(t, tr)
	if !on {
		t.Fatalf("the visual cursor at line %d left the window %d-%d after a shrink", line, top, bottom)
	}
}

func TestAVisualCursorAtTheEndStaysOnScreenWhenTheViewShrinks(t *testing.T) {
	tr := visualAtTheEnd(t, 60, 20)

	tr.resize(60, 8)

	line, top, bottom, on := cursorOnScreen(t, tr)
	if !on {
		t.Fatalf("the visual cursor at line %d left the window %d-%d after a shrink", line, top, bottom)
	}
}

func TestAVisualCursorOnTheLastRowStaysOnScreenWhenTheViewShrinks(t *testing.T) {
	tr := visualAtTheEnd(t, 60, 20)
	tr.key('G')
	if line, _, bottom, on := cursorOnScreen(t, tr); !on || line < bottom-1 {
		t.Fatalf("fixture: want the cursor on the last rows, line %d bottom %d", line, bottom)
	}

	tr.resize(60, 8)

	line, top, bottom, on := cursorOnScreen(t, tr)
	if !on {
		t.Fatalf("the visual cursor at line %d left the window %d-%d after a shrink", line, top, bottom)
	}
}

func TestAVisualCursorScrolledOutOfViewStaysWhereItWasThroughAResizeAndBack(t *testing.T) {
	tr := visualAtTheEnd(t, 60, 20)
	tr.offset = max(tr.offset-40, 0)
	if _, _, _, on := cursorOnScreen(t, tr); on {
		t.Fatal("fixture: want the view scrolled away from the visual cursor")
	}
	before := tr.offset

	tr.resize(67, 23)
	tr.resize(60, 20)

	if tr.offset != before {
		t.Fatalf("offset %d after a resize and back, was %d: the resize pulled the view to the cursor", tr.offset, before)
	}
}
