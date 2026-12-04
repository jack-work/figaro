package cli

import (
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

func otherAriaClient(turns int) *aria.Client {
	c := aria.NewClient()
	parts := make([]aria.TurnPart, turns)
	for i := range parts {
		parts[i] = aria.TurnPart{Turn: aria.Turn{ID: uint64(i + 1), Sealed: true, Nodes: []livedoc.Node{{Type: livedoc.NodeProse, Markdown: "other aria"}}}}
	}
	c.Apply(aria.Page{Parts: parts}, aria.Notify)
	return c
}

func TestSwitchingSubjectMidFillLeavesNoPendingRowsAndNoForeignRows(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	if tr.rowsPending() == 0 {
		t.Fatal("setup: a resize must leave rows pending")
	}
	tr.retarget(otherAriaClient(3), "other", newSessionStatus("other", time.Now()), 0)
	if tr.rowsPending() != 0 || tr.lazy.on {
		t.Fatal("pending rows of the aria that was left survived the switch")
	}
	tr.fillRows(time.Hour)
	for k := range tr.rowCache {
		if k.turn() > 3 {
			t.Fatalf("a row of the old aria (turn %d) was rendered into the new aria's cache", k.turn())
		}
	}
}

func TestAdoptingAParkedSubjectMidFillLeavesNoPendingRows(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	p := &parkedSubject{client: otherAriaClient(3)}
	tr.adopt(p, newSessionStatus("other", time.Now()), false, 0)
	if tr.rowsPending() != 0 || tr.lazy.on {
		t.Fatal("pending rows of the aria that was left survived the adoption")
	}
	tr.fillRows(time.Hour)
	for k := range tr.rowCache {
		if k.turn() > 3 {
			t.Fatalf("a row of the old aria (turn %d) was rendered into the adopted aria's cache", k.turn())
		}
	}
}

func TestAMessageChangedMidFillIsNotWrittenBackStale(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	if tr.rowsPending() == 0 {
		t.Fatal("setup: a resize must leave rows pending")
	}
	turn := keyOf(tr.lazy.pending[len(tr.lazy.pending)-1].m).turn()
	tr.dropTurnsRows(map[int]struct{}{turn: {}})
	for tr.rowsPending() > 0 {
		tr.fillRows(time.Hour)
	}
	for k := range tr.rowCache {
		if k.turn() == turn {
			t.Fatalf("the held copy of turn %d was written back after the turn changed", turn)
		}
	}
}

func TestInvalidatingRowsMidFillDropsThePendingList(t *testing.T) {
	tr := resizeBenchTranscript(60, 12)
	tr.resize(80, 40)
	tr.invalidateRows()
	if tr.rowsPending() != 0 || tr.lazy.on {
		t.Fatal("rows stayed pending after every row was invalidated")
	}
}
