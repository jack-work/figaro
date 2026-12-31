package cli

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	livelog "github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/sdk/aria"
)

type pagedHistory struct{ *livelog.Server }

func (h pagedHistory) Read(_ context.Context, at aria.Anchor, _ int) (aria.Page, error) {
	return h.Server.Read(at, 400), nil
}

func (h pagedHistory) ReadBefore(_ context.Context, at aria.Anchor, _ int) (aria.Page, error) {
	return h.Server.ReadBefore(at, aria.Anchor{}, 400), nil
}

func (h pagedHistory) Queued(context.Context) (*rpc.QueuedResponse, error) {
	return &rpc.QueuedResponse{}, nil
}

func typedHistoryInput(t *testing.T) (*interactiveInput, *transcript) {
	t.Helper()
	turns := jumpTurns(1, 60)
	server := livelog.NewServer()
	for i := range turns {
		sender := "0123456789abcdef0123456789abcdef"
		if id := turns[i].ID; id == 5 || id == 25 || id == 45 {
			sender = "Gluck"
		}
		turns[i].InquirySegments = []aria.InquirySegment{{Sender: sender, Text: turns[i].Inquiry}}
		server.Commit(turns[i])
	}
	in, lt := navInput(t, &countingWriter{}, false)
	in.fcli = pagedHistory{server}
	lt.enterTranscript()
	lt.apply(server.ReadBefore(aria.Anchor{Turn: 61}, aria.Anchor{}, 400))
	lt.tr.client.SetMoreBefore(true)
	return in, lt.tr
}

// A key bound to ":typed-prev" runs beside the input loop, which reads history
// for its own keys only. The jump then waited for the next key.
func TestATypedJumpByCommandReadsTheHistoryItNeeds(t *testing.T) {
	in, tr := typedHistoryInput(t)
	for _, want := range []int{45, 25, 5} {
		in.execCommand("typed-prev Gluck")
		settle(t, in)
		if tr.jump != nil || tr.selection.focus.turn != want {
			t.Fatalf("landed on %d, jump %+v, want %d; note %q", tr.selection.focus.turn, tr.jump, want, tr.jumpNote)
		}
	}
}

// History read for a jump leaves a gap below it, and the cursor's line was
// looked up as if every entry carried its turn.
func TestTheVisualCursorStandsInViewAfterAJump(t *testing.T) {
	in, tr := typedHistoryInput(t)
	for _, turn := range []int{45, 25} {
		in.execCommand("typed-prev Gluck")
		settle(t, in)
		tr.enterVisual()
		if at := tr.visual.cursor.ref; at.turn != turn || !tr.visualCursorOnScreen() {
			t.Fatalf("the cursor is at %+v, on screen %v, want turn %d", at, tr.visualCursorOnScreen(), turn)
		}
		tr.leaveVisual()
	}
}

func TestAJumpTakesTheVisualCursorAlong(t *testing.T) {
	in, tr := typedHistoryInput(t)
	tr.enterVisual()
	for _, turn := range []int{45, 25} {
		in.mu.Lock()
		tr.startJump(jumpTarget{turn: turn})
		in.mu.Unlock()
		in.pageTranscript()
		settle(t, in)
		if at := tr.visual.cursor.ref; at.turn != turn || !tr.visualCursorOnScreen() {
			t.Fatalf("the cursor is at %+v, on screen %v, want turn %d", at, tr.visualCursorOnScreen(), turn)
		}
	}
}

func TestATypedJumpPressedWhileAnotherReadsIsMadeAfterIt(t *testing.T) {
	in, tr := typedHistoryInput(t)
	slow := &heldHistory{pagedHistory: in.fcli.(pagedHistory), ready: make(chan struct{})}
	in.fcli = slow
	for range 3 {
		in.execCommand("typed-prev Gluck")
	}
	close(slow.ready)
	settle(t, in)
	if got := tr.selection.focus.turn; got != 5 {
		t.Fatalf("three presses landed on turn %d, want 5", got)
	}
}

type heldHistory struct {
	pagedHistory
	ready chan struct{}
}

func (h *heldHistory) ReadBefore(ctx context.Context, at aria.Anchor, n int) (aria.Page, error) {
	<-h.ready
	return h.pagedHistory.ReadBefore(ctx, at, n)
}
