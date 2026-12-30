package cli

import "testing"

func TestOlderHistoryAboveDoesNotMoveTheLineBeingRead(t *testing.T) {
	for _, up := range []int{33, 32, 30, 20} {
		tr, wire := deepJumpFixture(t, jumpTurns(1, 40), 4)
		tr.settle()
		for range up {
			tr.key('k')
		}
		below := tr.index.total - tr.offset
		serve(t, tr, wire)
		tr.settle()
		if now := tr.index.total - tr.offset; now != below {
			t.Errorf("%d lines up: %d lines below the top of the screen, %d after older history came", up, below, now)
		}
	}
}
