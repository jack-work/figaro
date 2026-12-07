package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

// A find typed from the top lands its hit where the reader can see it: below
// the sticky question, not on the body row the header paints over.
func TestFindFromTheTopLandsBelowTheStickyQuestion(t *testing.T) {
	var turns []aria.TurnPart
	for i := 1; i <= 6; i++ {
		turns = append(turns, aria.TurnPart{Turn: aria.Turn{
			ID: uint64(i), Sealed: true, Inquiry: "kind=7 again",
			InquirySegments: []aria.InquirySegment{{Text: "kind=7 again"}},
			Nodes: []livedoc.Node{{Type: livedoc.NodeProse,
				Markdown: "needle-" + strings.Repeat("x", i) + " a short reply with a findable word."}},
		}})
	}
	var out countingWriter
	settings := &renderSettings{sticky: true}
	status := newSessionStatus("aria0001", time.Unix(0, 0))
	lt := newLivelogTurn(&out, 100, 20, settings, "aria0001", time.Unix(0, 0), status, nil, nil)
	lt.enterTranscript()
	lt.apply(aria.Page{Parts: turns})
	in := &interactiveInput{
		lt: lt, fcli: stubHistoryClient{turns}, mu: new(renderLock), set: settings,
		figaroID: "aria0001", cancel: func() {}, disconnectCh: make(chan struct{}, 1),
	}
	in.consume([]byte("\x1b[H"))
	in.consume([]byte("/findable\r"))
	tr := lt.tr
	hit := tr.matchAt
	if !hit.valid() {
		t.Fatal("the find landed nowhere")
	}
	body, _ := tr.layout(len(tr.footLines()))
	if head := tr.headRows(); hit.line < tr.offset+head || hit.line >= tr.offset+body {
		t.Fatalf("hit on line %d is not on screen below the %d-row sticky header: offset %d, body %d",
			hit.line, head, tr.offset, body)
	}
	if !strings.Contains(pitText(tr.lineAt(hit.line)), "findable") {
		t.Fatalf("hit line %d reads %q", hit.line, pitText(tr.lineAt(hit.line)))
	}
}
