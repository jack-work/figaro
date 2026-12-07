package store

import (
	"sync/atomic"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

type Event struct {
	Version uint64
	Applied message.Patch
	Missed  int
}

type Subscription struct {
	C    <-chan Event
	Snap form.Snapshot
	At   uint64

	form   *Form
	ch     chan Event
	missed atomic.Int64
}

func (s *Subscription) Source() *Form { return s.form }

func (s *Subscription) Missed() int64 { return s.missed.Load() }

func (f *Form) SubscribeFrom(buffer int) *Subscription {
	if buffer <= 0 {
		buffer = 64
	}
	s := &Subscription{form: f, ch: make(chan Event, buffer)}
	s.C = s.ch

	for {
		old := f.subs.Load()
		next := make([]*Subscription, len(*old), len(*old)+1)
		copy(next, *old)
		next = append(next, s)
		if f.subs.CompareAndSwap(old, &next) {
			break
		}
	}
	st := f.state.Load()
	s.Snap, s.At = st.snap, st.version
	return s
}

func (s *Subscription) Close() {
	f := s.form
	if f == nil {
		return
	}
	s.form = nil
	for {
		old := f.subs.Load()
		next := make([]*Subscription, 0, len(*old))
		for _, x := range *old {
			if x != s {
				next = append(next, x)
			}
		}
		if f.subs.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (f *Form) publish(events []Commit) {
	subs := f.subs.Load()
	if len(*subs) == 0 {
		return
	}
	for _, s := range *subs {
		for _, ev := range events {
			if n := s.missed.Load(); n > 0 {
				select {
				case s.ch <- Event{Version: ev.Version, Missed: int(n)}:
					s.missed.Add(-n)
				default:
					s.missed.Add(1)
					continue
				}
			}
			select {
			case s.ch <- Event{Version: ev.Version, Applied: ev.Patch}:
			default:
				s.missed.Add(1)
			}
		}
	}
}

func subsInit(p *atomic.Pointer[[]*Subscription]) {
	empty := []*Subscription{}
	p.Store(&empty)
}
