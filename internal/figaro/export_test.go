package figaro

import "time"

// HoldSpoolWrites makes every spool write wait for gate, the way a stalled fsync would.
func HoldSpoolWrites(s *Spool, gate <-chan struct{}) {
	s.hold = func() { <-gate }
}

func SetSpoolLandBound(d time.Duration) func() {
	prev := spoolLandBound
	spoolLandBound = d
	return func() { spoolLandBound = prev }
}
