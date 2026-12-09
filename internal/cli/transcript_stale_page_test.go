package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	livelog "github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/sdk/aria"
)

type gatedReader struct {
	travelReader
	asked   chan struct{}
	release chan struct{}
	fail    bool
}

func (r *gatedReader) Read(ctx context.Context, at aria.Anchor, budget int) (aria.Page, error) {
	r.asked <- struct{}{}
	<-r.release
	if r.fail {
		return aria.Page{}, errors.New("connection closed")
	}
	return r.travelReader.Read(ctx, at, budget)
}

func (r *gatedReader) ReadBefore(ctx context.Context, at aria.Anchor, budget int) (aria.Page, error) {
	r.asked <- struct{}{}
	<-r.release
	if r.fail {
		return aria.Page{}, errors.New("connection closed")
	}
	return r.travelReader.ReadBefore(ctx, at, budget)
}

func spokenTurns(who string, count, nodes int) []aria.Turn {
	var turns []aria.Turn
	for id := 1; id <= count; id++ {
		tn := aria.Turn{ID: uint64(id), Sealed: true, Inquiry: fmt.Sprintf("%s question %d", who, id)}
		for n := 0; n < nodes; n++ {
			tn.Nodes = append(tn.Nodes, livedoc.Node{Type: livedoc.NodeTool, Name: "bash", Status: livedoc.StatusOK,
				Output: strings.Repeat("payload ", 512), Summary: fmt.Sprintf("%s turn %d node %d", who, id, n)})
		}
		turns = append(turns, tn)
	}
	return turns
}

func jumpTo(in *interactiveInput, tg jumpTarget) {
	in.mu.Lock()
	in.lt.tr.startJump(tg)
	in.mu.Unlock()
	in.pageTranscript()
}

func heldInquiries(in *interactiveInput, who string) []string {
	var out []string
	in.lt.client.ForEachIn(aria.Anchor{}, aria.Anchor{Turn: ^uint64(0)}, func(m aria.Message) bool {
		if strings.HasPrefix(m.Inquiry, who+" ") {
			out = append(out, m.Inquiry)
		}
		return true
	})
	return out
}

// A page read for one aria must never land in the next one, and its failure
// must not cancel the next aria's jump: a second attend inside the read
// window is the case.
func TestStalePageReadIsDroppedAcrossAnAttend(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("read-fails=%v", fail), func(t *testing.T) {
			in, _ := travelFixture(t, 8, 64)
			x := &gatedReader{travelReader: travelReader{turns: spokenTurns("X", 8, 64)},
				asked: make(chan struct{}, 4), release: make(chan struct{}), fail: fail}
			in.mu.Lock()
			in.fcli = x
			in.mu.Unlock()
			jumpTo(in, jumpTarget{turn: 1})
			select {
			case <-x.asked:
			case <-time.After(5 * time.Second):
				t.Fatal("the jump never read")
			}

			y := &travelReader{turns: spokenTurns("Y", 8, 64)}
			in.mu.Lock()
			in.figaroID = "yaria"
			in.fcli = y
			in.subjectGen++
			in.lt.retarget("yaria", newSessionStatus("yaria", time.Time{}), 0)
			in.lt.apply(livelog.PaginateBefore(y.turns, aria.Anchor{}, aria.Anchor{}, 8192))
			in.lt.client.SetMoreBefore(true)
			in.lt.setHistoryFetcher(in.historyFetcher())
			in.mu.Unlock()
			jumpTo(in, jumpTarget{turn: 2})

			close(x.release)
			settle(t, in)
			in.mu.Lock()
			leaked := heldInquiries(in, "X")
			in.mu.Unlock()
			if len(leaked) > 0 {
				t.Fatalf("X's page landed in Y: %v", leaked)
			}
			assertInquiry(t, in, 2)
		})
	}
}

// The old aria's read is held open (its connection never closes): the new
// aria's jump must not wait on it.
func TestAStaleReadDoesNotHoldTheNewJump(t *testing.T) {
	in, _ := travelFixture(t, 8, 64)
	x := &gatedReader{travelReader: travelReader{turns: spokenTurns("X", 8, 64)},
		asked: make(chan struct{}, 4), release: make(chan struct{})}
	in.mu.Lock()
	in.fcli = x
	in.mu.Unlock()
	jumpTo(in, jumpTarget{turn: 1})
	select {
	case <-x.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the jump never read")
	}

	y := &travelReader{turns: spokenTurns("Y", 8, 64)}
	in.mu.Lock()
	in.figaroID = "yaria"
	in.fcli = y
	in.subjectGen++
	in.lt.retarget("yaria", newSessionStatus("yaria", time.Time{}), 0)
	in.lt.apply(livelog.PaginateBefore(y.turns, aria.Anchor{}, aria.Anchor{}, 8192))
	in.lt.client.SetMoreBefore(true)
	in.lt.setHistoryFetcher(in.historyFetcher())
	in.mu.Unlock()
	jumpTo(in, jumpTarget{turn: 2})

	deadline := time.Now().Add(time.Second)
	for {
		in.mu.Lock()
		landed := in.lt.tr.jump == nil && in.lt.tr.selection.focus.nodeRef.turn == 2
		in.mu.Unlock()
		if landed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Y's jump waited on X's open read")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(x.release)
	settle(t, in)
	in.mu.Lock()
	leaked := heldInquiries(in, "X")
	in.mu.Unlock()
	if len(leaked) > 0 {
		t.Fatalf("X's page landed in Y: %v", leaked)
	}
	assertInquiry(t, in, 2)
}

// When the orphaned read finally returns, the new subject's read is still
// in flight: the orphan must leave its state alone.
func TestAnOrphanedReadLeavesTheNewReadInFlight(t *testing.T) {
	in, _ := travelFixture(t, 8, 64)
	x := &gatedReader{travelReader: travelReader{turns: spokenTurns("X", 8, 64)},
		asked: make(chan struct{}, 4), release: make(chan struct{})}
	in.mu.Lock()
	in.fcli = x
	in.mu.Unlock()
	jumpTo(in, jumpTarget{turn: 1})
	<-x.asked
	in.mu.Lock()
	xDone := in.pageDone
	in.mu.Unlock()

	y := &gatedReader{travelReader: travelReader{turns: spokenTurns("Y", 8, 64)},
		asked: make(chan struct{}, 4), release: make(chan struct{})}
	in.mu.Lock()
	in.figaroID = "yaria"
	in.fcli = y
	in.subjectGen++
	in.lt.retarget("yaria", newSessionStatus("yaria", time.Time{}), 0)
	in.lt.apply(livelog.PaginateBefore(y.turns, aria.Anchor{}, aria.Anchor{}, 8192))
	in.lt.client.SetMoreBefore(true)
	in.lt.setHistoryFetcher(in.historyFetcher())
	in.mu.Unlock()
	jumpTo(in, jumpTarget{turn: 1})
	<-y.asked
	in.mu.Lock()
	yDone := in.pageDone
	in.mu.Unlock()

	close(x.release)
	<-xDone
	in.mu.Lock()
	inFlight, done := in.pageInFlight, in.pageDone
	in.mu.Unlock()
	if !inFlight || done != yDone {
		t.Fatalf("the orphan cleared the live read: in flight %v, done is Y's %v", inFlight, done == yDone)
	}
	close(y.release)
	settle(t, in)
	assertInquiry(t, in, 1)
}
