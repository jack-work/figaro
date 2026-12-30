package hierarchy

import (
	"fmt"
	"maps"
	"sync/atomic"
)

type BusyError struct {
	Node string
	By   Op
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("%s: a %s that touches it has not ended; try again", e.Node, e.By)
}

type claims struct{ held atomic.Pointer[map[string]Op] }

func (c *claims) all() map[string]Op {
	if held := c.held.Load(); held != nil {
		return *held
	}
	return nil
}

func (c *claims) busy(mine map[string]bool, ids ...string) error {
	all := c.all()
	for _, id := range ids {
		if by, held := all[id]; held && !mine[id] {
			return &BusyError{Node: id, By: by}
		}
	}
	return nil
}

func (c *claims) take(ids map[string]bool, by Op) (release func(), err error) {
	change := func(edit func(next map[string]Op) error) error {
		for {
			old := c.held.Load()
			next := map[string]Op{}
			if old != nil {
				next = maps.Clone(*old)
			}
			if err := edit(next); err != nil {
				return err
			}
			if c.held.CompareAndSwap(old, &next) {
				return nil
			}
		}
	}
	err = change(func(next map[string]Op) error {
		for id := range ids {
			if other, held := next[id]; held {
				return &BusyError{Node: id, By: other}
			}
			next[id] = by
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return func() {
		_ = change(func(next map[string]Op) error {
			for id := range ids {
				delete(next, id)
			}
			return nil
		})
	}, nil
}
