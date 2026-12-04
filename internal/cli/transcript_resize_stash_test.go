package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

func TestAWidthStashedBeforeASwitchDoesNotServeTheOldAriasRows(t *testing.T) {
	tr := stickyPager(t, 1, 3, 12, 24)
	tr.resize(80, 24)
	tr.completeRows()
	tr.buildIndex()
	b := aria.NewClient()
	var parts []aria.TurnPart
	for i := range 3 {
		id := uint64(1 + i)
		var ns []livedoc.Node
		for n := range 12 {
			ns = append(ns, livedoc.Node{Type: livedoc.NodeProse, Markdown: fmt.Sprintf("OTHER%d-%d", id, n)})
		}
		parts = append(parts, aria.TurnPart{Turn: aria.Turn{ID: id, Inquiry: fmt.Sprintf("COUSIN%d", id), Sealed: true, Nodes: ns}})
	}
	b.Apply(aria.Page{Parts: parts}, aria.Notify)
	tr.retarget(b, "aria5678", newSessionStatus("aria5678", time.Now()), 0)
	tr.follow = false
	tr.buildIndex()
	tr.resize(60, 24)
	tr.completeRows()
	tr.buildIndex()
	var all []string
	for i := range tr.index.entries {
		for _, r := range tr.index.entries[i].rows {
			all = append(all, r.text)
		}
	}
	text := strings.Join(plain(all), "\n")
	if strings.Contains(text, "NODE") || strings.Contains(text, "QUESTION") {
		t.Fatalf("after switching arias and returning to a stashed width the pager shows the aria it left:\n%s", text[:min(len(text), 400)])
	}
	if !strings.Contains(text, "OTHER") {
		t.Fatalf("the new aria's text is missing:\n%s", text[:min(len(text), 400)])
	}
}

func TestABackfillSliceAfterASwitchDoesNotPanic(t *testing.T) {
	tr := resizeBenchTranscript(50, 12)
	tr.resize(70, 40)
	tr.buildIndex()
	if tr.rowsPending() == 0 {
		t.Skip("nothing pending")
	}
	b := aria.NewClient()
	b.Apply(aria.Page{Parts: []aria.TurnPart{{Turn: aria.Turn{ID: 1, Sealed: true}}}}, aria.Notify)
	tr.retarget(b, "aria5678", newSessionStatus("aria5678", time.Now()), 0)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("a backfill slice after retarget panicked: %v", r)
		}
	}()
	tr.fillRows(time.Hour)
}
