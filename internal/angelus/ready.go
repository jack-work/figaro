package angelus

import "sync"

type readiness struct {
	once sync.Once
	ch   chan struct{}
}

func (r *readiness) done() chan struct{} {
	r.once.Do(func() { r.ch = make(chan struct{}) })
	return r.ch
}

func (a *Angelus) Ready() <-chan struct{} { return a.ready.done() }
