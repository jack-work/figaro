package figaro

import (
	"bytes"
	"time"
)

// HoldSpoolWrites makes every spool write wait for gate, the way a stalled fsync would.
func HoldSpoolWrites(s *Spool, gate <-chan struct{}) {
	s.hold = func([]byte) { <-gate }
}

func SetSpoolLandBound(d time.Duration) func() {
	prev := spoolLandBound
	spoolLandBound = d
	return func() { spoolLandBound = prev }
}

// HoldResumeMarkWrite makes only the write that records a resume wait for gate,
// and says on entered when that write is stalled.
func HoldResumeMarkWrite(s *Spool, gate <-chan struct{}, entered chan<- struct{}) {
	s.hold = func(data []byte) {
		if !bytes.Contains(data, []byte(`"resumed":true`)) {
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
}

func ResumeWaiting(a *Agent) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.resumeWait != nil
}
