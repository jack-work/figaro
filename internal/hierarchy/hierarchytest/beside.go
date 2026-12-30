package hierarchytest

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/internal/hierarchy"
)

const waits = 40 * time.Millisecond

type Meeting struct {
	run   func()
	begun atomic.Bool
	done  chan struct{}
}

func Meet(run func()) *Meeting { return &Meeting{run: run, done: make(chan struct{})} }

func (m *Meeting) Now() {
	if !m.begun.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer close(m.done)
		m.run()
	}()
	select {
	case <-m.done:
	case <-time.After(waits):
	}
}

func (m *Meeting) Begun() bool { return m.begun.Load() }

func (m *Meeting) Wait() { <-m.done }

type Engine struct {
	hierarchy.Engine
	At func(point, id string)
}

func (e Engine) Drawn(id string) (string, bool) {
	up, ok := e.Engine.Drawn(id)
	e.At("read", id)
	return up, ok
}

func (e Engine) Draws() bool {
	d, ok := e.Engine.(interface{ Draws() bool })
	return !ok || d.Draws()
}

func (e Engine) Doomed(id string) bool {
	d, ok := e.Engine.(interface{ Doomed(string) bool })
	return ok && d.Doomed(id)
}

func (e Engine) Buried(id string) bool {
	d, ok := e.Engine.(interface{ Buried(string) bool })
	return ok && d.Buried(id)
}

func (e Engine) WriteDrawn(set map[string]string, remove []string, on *hierarchy.Version, ask func() error) error {
	if len(set)+len(remove) > 0 {
		e.At("write", "")
	}
	return e.Engine.WriteDrawn(set, remove, on, ask)
}

func (e Engine) MoveStorage(id, under string) error {
	e.At("history", id)
	return e.Engine.MoveStorage(id, under)
}

func (e Engine) Remove(id string, recursive bool, expect []string, homes map[string]string, formAt uint64) error {
	e.At("remove", id)
	return e.Engine.Remove(id, recursive, expect, homes, formAt)
}

type Guard struct {
	hierarchy.Guard
	At func(point, id string)
}

func (g Guard) Check(ctx context.Context, by hierarchy.Principal, p hierarchy.Plan) (hierarchy.Verdict, error) {
	v, err := g.Guard.Check(ctx, by, p)
	g.At("judged", p.Node)
	return v, err
}

func (g Guard) MayConsent(ctx context.Context, by hierarchy.Principal, parent string) error {
	err := g.Guard.MayConsent(ctx, by, parent)
	g.At("consent", parent)
	return err
}

type committer interface {
	Moved([]hierarchy.Move)
	AfterCommit(hierarchy.Plan)
}

func (g Guard) Moved(moves []hierarchy.Move) {
	if c, ok := g.Guard.(committer); ok {
		c.Moved(moves)
	}
}

func (g Guard) AfterCommit(p hierarchy.Plan) {
	g.At("landed", p.Node)
	if c, ok := g.Guard.(committer); ok {
		c.AfterCommit(p)
	}
}
