package cli

import (
	"testing"
	"time"

	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/sdk/aria"
)

func TestAViewPinnedToTheEndStaysThereThroughAResizeAndBack(t *testing.T) {
	client := aria.NewClient()
	applyTail(client, readBefore(tallHistory(6, 12), recentCursor, transcriptPageSize))
	tr := newTranscript(ldrender.NewFakeTerminal(60, 20), 60, 20, ldrender.NodeText{}, client, "aria", time.Time{})
	tr.enter()
	tr.stopFollowing()
	tr.render()
	end := func() int { _, o := tr.layout(len(tr.footLines())); return o }
	if tr.offset != end() || end() == 0 {
		t.Fatalf("fixture: want a view pinned to the end of a long transcript, offset %d end %d", tr.offset, end())
	}

	tr.resize(67, 23)
	tr.resize(60, 20)

	if tr.offset != end() {
		t.Fatalf("offset %d after a resize and back, the end is %d: the view lost the end", tr.offset, end())
	}
}
