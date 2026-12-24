package store

import (
	"maps"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type studyDoubt struct {
	raised uint64
	all    uint64
	of     map[string]uint64
}

func (d *studyDoubt) holds(source string) bool {
	return d != nil && (d.all > 0 || d.of[strings.TrimPrefix(source, "@")] > 0)
}

func (d *studyDoubt) any() bool { return d != nil && (d.all > 0 || len(d.of) > 0) }

func (d *studyDoubt) raise(sources []string) {
	if len(sources) == 0 {
		return
	}
	d.raised++
	for _, source := range sources {
		d.of[strings.TrimPrefix(source, "@")] = d.raised
	}
}

func (b *XwalBackend) changeDoubt(edit func(next *studyDoubt)) {
	for {
		old := b.doubt.Load()
		next := &studyDoubt{of: map[string]uint64{}}
		if old != nil {
			next.raised, next.all = old.raised, old.all
			maps.Copy(next.of, old.of)
		}
		edit(next)
		if b.doubt.CompareAndSwap(old, next) {
			return
		}
	}
}

func (b *XwalBackend) doubtStudiersOf(sources ...string) {
	b.changeDoubt(func(next *studyDoubt) { next.raise(sources) })
}

func (b *XwalBackend) doubtAllStudiers() {
	b.changeDoubt(func(next *studyDoubt) {
		next.raised++
		next.all = next.raised
	})
}

func (b *XwalBackend) doubtsRaised() uint64 {
	if d := b.doubt.Load(); d != nil {
		return d.raised
	}
	return 0
}

func (b *XwalBackend) settleDoubts(before uint64, failed []string) {
	b.changeDoubt(func(next *studyDoubt) {
		if bearing := b.bearing.Load(); bearing != nil && len(*bearing) > 0 {
			next.raise(failed)
			return
		}
		if next.all <= before {
			next.all = 0
		}
		maps.DeleteFunc(next.of, func(_ string, at uint64) bool { return at <= before })
		next.raise(failed)
	})
}

func (b *XwalBackend) inDoubt(source string) bool { return b.doubt.Load().holds(source) }

func (b *XwalBackend) StudiersInDoubt() bool { return b.doubt.Load().any() }

func (b *XwalBackend) mayBeStudied(source string) func(present form.Snapshot) bool {
	return func(present form.Snapshot) bool { return studiedIn(present) || b.inDoubt(source) }
}

func (b *XwalBackend) doubtWhatItDeclares(id string) {
	declared, err := b.studiesOfBoundForm(id)
	if err != nil {
		b.doubtAllStudiers()
		return
	}
	b.doubtStudiersOf(declared...)
}

func (b *XwalBackend) isBearing(id string) bool {
	bearing := b.bearing.Load()
	return bearing != nil && (*bearing)[strings.TrimPrefix(id, "@")] > 0
}

func (b *XwalBackend) bears(id string) (born func()) {
	id = strings.TrimPrefix(id, "@")
	b.shiftBearing(id, 1)
	return func() { b.shiftBearing(id, -1) }
}

func (b *XwalBackend) shiftBearing(id string, by int) {
	for {
		old := b.bearing.Load()
		next := map[string]int{}
		if old != nil {
			maps.Copy(next, *old)
		}
		if next[id] += by; next[id] <= 0 {
			delete(next, id)
		}
		if b.bearing.CompareAndSwap(old, &next) {
			return
		}
	}
}
