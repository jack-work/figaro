package actor

import (
	"context"
	"sync"
)

type Coalescer[E any] interface {
	Coalesce(pending []E) (taken int, folded E)
}

type Queue[E any] struct {
	mu      sync.Mutex
	cond    *sync.Cond
	pending []E
	held    bool
	closed  bool
	fold    Coalescer[E]
	done    chan struct{}
}

func Start[E any](ctx context.Context, handle func(E), fold Coalescer[E]) *Queue[E] {
	q := &Queue[E]{fold: fold, done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	if handle != nil {
		go func() {
			for {
				item, ok := q.Recv()
				if !ok {
					return
				}
				handle(item)
			}
		}()
	}
	if ctx != nil {
		go func() {
			select {
			case <-ctx.Done():
				q.Close()
			case <-q.done:
			}
		}()
	}
	return q
}

func (q *Queue[E]) Send(item E) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.pending = append(q.pending, item)
	q.cond.Broadcast()
	return true
}

func (q *Queue[E]) Recv() (E, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held = false
	for len(q.pending) == 0 && !q.closed {
		q.cond.Wait()
	}
	var zero E
	if len(q.pending) == 0 {
		return zero, false
	}
	if q.fold != nil {
		if taken, folded := q.fold.Coalesce(q.pending); taken > 0 {
			q.dropLocked(taken)
			q.held = true
			return folded, true
		}
	}
	item := q.pending[0]
	q.dropLocked(1)
	q.held = true
	return item, true
}

func (q *Queue[E]) Do(fn func(pending []E) []E) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = fn(q.pending)
	q.cond.Broadcast()
}

func (q *Queue[E]) Read(fn func(pending []E)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	fn(q.pending)
}

func (q *Queue[E]) TakeWhile(keep func(E) bool) []E {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for n < len(q.pending) && keep(q.pending[n]) {
		n++
	}
	if n == 0 {
		return nil
	}
	taken := append([]E(nil), q.pending[:n]...)
	q.dropLocked(n)
	return taken
}

func (q *Queue[E]) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending)
}

func (q *Queue[E]) IsIdle() bool { return q.Len() == 0 }

func (q *Queue[E]) Quiet() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending) == 0 && !q.held
}

func (q *Queue[E]) Closed() bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}

func (q *Queue[E]) Close() {
	q.mu.Lock()
	already := q.closed
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
	if !already {
		close(q.done)
	}
}

func (q *Queue[E]) Done() <-chan struct{} { return q.done }

func (q *Queue[E]) dropLocked(n int) {
	copy(q.pending, q.pending[n:])
	q.pending = q.pending[:len(q.pending)-n]
}
