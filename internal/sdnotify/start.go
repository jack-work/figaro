package sdnotify

import (
	"fmt"
	"time"
)

type Start struct {
	Notifier *Notifier
	Every    time.Duration
	Extend   time.Duration
	Progress func() (stage string, n int64)
	LogEvery time.Duration
	Log      func(stage string, n int64, moving bool)
}

func (s Start) Beat(ready <-chan struct{}) {
	if !s.Notifier.Active() {
		return
	}
	t := time.NewTicker(s.Every)
	defer t.Stop()
	_, last := s.Progress()
	logged, loggedAt := last, time.Now()
	for {
		select {
		case <-ready:
			return
		case <-t.C:
		}
		stage, n := s.Progress()
		lines := []string{fmt.Sprintf("STATUS=%s (progress %d)", stage, n)}
		if n != last {
			lines = append(lines, fmt.Sprintf("EXTEND_TIMEOUT_USEC=%d", s.Extend.Microseconds()))
			last = n
		}
		_ = s.Notifier.Send(lines...)
		if s.Log != nil && s.LogEvery > 0 && time.Since(loggedAt) >= s.LogEvery {
			s.Log(stage, n, n != logged)
			logged, loggedAt = n, time.Now()
		}
	}
}
