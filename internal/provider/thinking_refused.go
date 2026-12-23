package provider

import (
	"sync"
	"sync/atomic"
)

type ThinkingRefused struct {
	Channel string
	Err     error
}

func (e *ThinkingRefused) Error() string { return e.Err.Error() }
func (e *ThinkingRefused) Unwrap() error { return e.Err }

const (
	refusedAskAgain = "ask again: the next turn leaves out the earlier thinking"
	refusedWayOut   = "the earlier thinking was already left out, so asking again does not help: start with 'figaro new', or, if a role points at this figaro, hand over with 'figaro succeed'"
)

func refusedAdvice(leftOut bool) string {
	if leftOut {
		return refusedWayOut
	}
	return refusedAskAgain
}

type refusalCounts struct{ of sync.Map }

var thinkingRefusals refusalCounts

func (c *refusalCounts) add(aria string) int64 {
	n, _ := c.of.LoadOrStore(aria, new(atomic.Int64))
	return n.(*atomic.Int64).Add(1)
}
