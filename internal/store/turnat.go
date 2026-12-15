package store

import (
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func TurnAtLT(log arialog.Log[message.Message], lt uint64) (turn uint64, exact bool) {
	if log == nil || lt == 0 {
		return 0, false
	}
	tail, ok := log.PeekTail()
	if !ok {
		return 0, false
	}
	top := lt // the highest LT that can answer
	if tail.LT <= lt {
		if tail.Payload.TurnID != 0 {
			return tail.Payload.TurnID, tail.LT == lt
		}
		exact, top = tail.LT == lt, tail.LT
	}
	first := tail.LT > lt
	// One record first, then windows for a run of zero-stamped records.
	for size := uint64(1); ; size = turnScanPage {
		start := uint64(1)
		if top > size {
			start = top - size + 1
		}
		window := log.ReadFrom(start, int(top-start+1))
		for i := len(window) - 1; i >= 0; i-- {
			e := window[i]
			if e.LT > top {
				continue
			}
			if first {
				exact, first = e.LT == lt, false
			}
			if id := e.Payload.TurnID; id != 0 {
				return id, exact
			}
		}
		if start <= 1 {
			return 0, exact
		}
		top = start - 1
	}
}

// turnScanPage is small: a record can carry a whole tool output, and the
// stamped record is almost always the next one down.
const turnScanPage = 16

// TurnStart is the LT of the record that opens turn, and the log's last turn.
// Stamps never fall as LT rises, so the owner of an LT is monotone and the
// opener is found by bisection: a few TurnAtLT reads, never a walk.
func TurnStart(log arialog.Log[message.Message], turn uint64) (first, last uint64, ok bool) {
	if log == nil {
		return 0, 0, false
	}
	tail, found := log.PeekTail()
	if !found {
		return 0, 0, false
	}
	last, _ = TurnAtLT(log, tail.LT)
	if turn == 0 || turn > last {
		return 0, last, false
	}
	lo, hi := uint64(1), tail.LT
	for lo < hi {
		mid := lo + (hi-lo)/2
		if owner, _ := TurnAtLT(log, mid); owner >= turn {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	if owner, exact := TurnAtLT(log, lo); owner != turn || !exact {
		return 0, last, false
	}
	return lo, last, true
}
