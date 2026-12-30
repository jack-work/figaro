package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	livelog "github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/sdk/aria"
)

type typedJumpFixture struct {
	History []struct {
		Inquiry  []string          `json:"inquiry"`
		Steering map[string]string `json:"steering"`
	} `json:"history"`
	Cases []struct {
		Name  string   `json:"name"`
		At    string   `json:"at"`
		Duke  string   `json:"duke"`
		By    string   `json:"by"`
		Keys  string   `json:"keys"`
		Count int      `json:"count"`
		Lands []string `json:"lands"`
		Note  string   `json:"note"`
	} `json:"cases"`
	Held []int `json:"held"`
}

func (f typedJumpFixture) turns() []aria.Turn {
	turns := jumpTurns(1, len(f.History))
	for i, h := range f.History {
		for _, sender := range h.Inquiry {
			turns[i].InquirySegments = append(turns[i].InquirySegments, aria.InquirySegment{Sender: sender, Text: turns[i].Inquiry})
		}
		for at, sender := range h.Steering {
			n, _ := strconv.Atoi(at)
			turns[i].Nodes[n].Type, turns[i].Nodes[n].Sender = livedoc.NodeSteering, sender
		}
	}
	return turns
}

func TestTheTypedKeysStopOnlyAtWhatAPersonTyped(t *testing.T) {
	var f typedJumpFixture
	raw, err := os.ReadFile("testdata/typed_jump.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	turns := f.turns()
	server := livelog.NewServer()
	for _, turn := range turns {
		server.Commit(turn)
	}
	for _, held := range f.Held {
		for _, c := range f.Cases {
			t.Run(fmt.Sprintf("%s/%d held", c.Name, held), func(t *testing.T) {
				tr, _ := deepJumpFixture(t, turns, held)
				tr.dukeTitle, tr.typedBy = c.Duke, c.By
				settleTypedJump(t, tr, server)
				if c.At != "" {
					target, err := parseJumpTarget(c.At)
					if err != nil {
						t.Fatal(err)
					}
					tr.startJump(target)
					settleTypedJump(t, tr, server)
				}
				for i, key := range c.Keys {
					tr.keyCount = c.Count
					tr.repeat(func() { tr.jumpTyped(map[rune]int{'j': 1, 'k': -1}[key]) })
					settleTypedJump(t, tr, server)
					ref := tr.selection.focus.nodeRef
					got := strconv.Itoa(ref.turn)
					if ref.index != inquiryNode {
						got += "." + strconv.Itoa(ref.index)
					}
					if got != c.Lands[i] {
						t.Fatalf("key %d (%c) landed on %s, want %s; note %q", i+1, key, got, c.Lands[i], tr.jumpNote)
					}
				}
				if tr.jumpNote != c.Note {
					t.Fatalf("note %q, want %q", tr.jumpNote, c.Note)
				}
			})
		}
	}
}

func settleTypedJump(t *testing.T, tr *transcript, server *livelog.Server) {
	t.Helper()
	const budget = 200
	for range 200 {
		req, need := tr.pageCursor()
		switch {
		case !need:
			return
		case req.fill != nil:
			for at := &req.fill.From; at != nil && !req.fill.To.Less(*at); {
				page := server.Read(*at, budget)
				tr.client.Apply(page, aria.Quiet)
				at = page.Next
			}
			tr.invalidateWindow()
			tr.settle()
			tr.jumpAdvance()
		case req.seek == seekForward:
			tr.applyPage(req, server.Read(req.at, budget))
		default:
			tr.applyPage(req, server.ReadBefore(req.at, aria.Anchor{}, budget))
		}
	}
	t.Fatal("the walk never ended")
}
