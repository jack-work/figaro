package disk

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/jack-work/figaro/figwal/segment"
)

const inheritsName = ".inherits"

const MaxInheritDepth = 4

func (l *Log) forkFirst(base uint64) bool {
	return l.parent != nil && l.forkBase > 1 && base == l.forkBase && len(l.sealed) == 0
}

func (l *Log) inheritsAt(base uint64) bool {
	return l.inherits > 1 && base == l.inherits
}

func (l *Log) holdsInheritedState(first, last uint64) bool {
	if l.inherits <= 1 || l.inherits-1 < first || l.inherits-1 > last || l.inherits-1 < l.forkBase {
		return false
	}
	for _, ss := range l.sealed {
		if ss.BaseIndex() == l.inherits {
			return !ss.hole
		}
	}
	return l.active != nil && l.active.BaseIndex() == l.inherits
}

type inheritedHeader struct {
	base   uint64
	header []byte
}

func (l *Log) resolveInherited(prev []byte, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return l.opts.OnSegmentOpen(prev, nil)
}

func (l *Log) setInherits(base uint64) {
	l.inherits = base
	l.inheritsNow.Store(base)
}

func (l *Log) warmInherited() {
	base, cached := l.inheritsNow.Load(), l.inherited.Load()
	if base <= 1 || (cached != nil && cached.base == base) {
		return
	}
	l.mu.RLock()
	parent := l.parent
	l.mu.RUnlock()
	if parent == nil {
		return
	}
	if h, err := l.resolveInherited(parent.StateAt(base - 1)); err == nil {
		l.inherited.Store(&inheritedHeader{base: base, header: h})
	}
}

func (l *Log) headerLocked(s *segment.Segment) ([]byte, error) {
	if !l.inheritsAt(s.BaseIndex()) {
		return s.Header(), nil
	}
	if h := l.inherited.Load(); h != nil && h.base == l.inherits {
		return h.header, nil
	}
	prev, err := l.stateAtLocked(l.inherits - 1)
	if errors.Is(err, ErrNotFound) && l.parent != nil {
		prev, err = l.parent.StateAt(l.inherits - 1)
	}
	h, err := l.resolveInherited(prev, err)
	if err != nil {
		return nil, err
	}
	l.inherited.Store(&inheritedHeader{base: l.inherits, header: h})
	return h, nil
}

func (l *Log) inheritByRefLocked(base uint64) (bool, error) {
	byRef := false
	if l.opts.InheritByRef {
		depth, err := l.parent.InheritDepth(l.forkBase - 1)
		if err != nil {
			return false, err
		}
		byRef = depth < MaxInheritDepth
	}
	if byRef {
		if err := l.writeInheritsLocked(base); err != nil {
			return false, err
		}
		l.setInherits(base)
		l.inherited.Store(nil)
		return true, nil
	}
	if l.inheritsAt(base) {
		if err := l.forgetInheritsLocked(); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (l *Log) writeInheritsLocked(base uint64) error {
	deferred := l.opts.DefersDirSync != nil && l.opts.DefersDirSync(l.dir)
	return writeIndexFileSync(l.dir, inheritsName, base, !deferred)
}

func (l *Log) forgetInheritsLocked() error {
	if err := os.Remove(filepath.Join(l.dir, inheritsName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l.setInherits(0)
	l.inherited.Store(nil)
	return observedSyncDir(l.dir)
}

func (l *Log) InheritDepth(idx uint64) (int, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.inheritDepthLocked(idx)
}

func (l *Log) inheritDepthLocked(idx uint64) (int, error) {
	if l.parent != nil && idx < l.forkBase {
		return l.parent.InheritDepth(idx)
	}
	s, err := l.findSegmentLocked(idx)
	if err != nil {
		return 0, err
	}
	if s == nil || !l.inheritsAt(s.BaseIndex()) {
		return 0, nil
	}
	d, err := l.inheritDepthLocked(l.inherits - 1)
	return d + 1, err
}

func (l *Log) InheritingSegment() uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.inherits == 0 {
		return 0
	}
	for _, ss := range l.sealed {
		if ss.BaseIndex() == l.inherits {
			return l.inherits
		}
	}
	if l.active != nil && l.active.BaseIndex() == l.inherits {
		return l.inherits
	}
	return 0
}

type InheritPlan struct {
	path   string
	count  uint64
	sealed int
	active bool
}

func (l *Log) PlanInheritOwnWatermark(same func(a, b []byte) bool) (InheritPlan, bool, error) {
	var (
		plan InheritPlan
		full []byte
	)
	l.mu.RLock()
	parent, base := l.parent, l.forkBase
	if !l.opts.InheritByRef || l.opts.OnSegmentOpen == nil || parent == nil || base <= 1 || l.readOnly || l.inherits != 0 {
		l.mu.RUnlock()
		return plan, false, nil
	}
	var s *segment.Segment
	switch {
	case len(l.sealed) > 0:
		if l.sealed[0].BaseIndex() != base || l.sealed[0].hole {
			l.mu.RUnlock()
			return plan, false, nil
		}
		var err error
		if s, err = l.openSealed(l.sealed[0]); err != nil {
			l.mu.RUnlock()
			return plan, false, err
		}
		plan.path = l.sealed[0].Path()
	case l.active != nil:
		if l.active.BaseIndex() != base {
			l.mu.RUnlock()
			return plan, false, nil
		}
		s, plan.path, plan.active = l.active, l.active.Path(), true
	default:
		l.mu.RUnlock()
		return plan, false, nil
	}
	plan.count, plan.sealed, full = s.Count(), len(l.sealed), s.Header()
	l.mu.RUnlock()
	depth, err := parent.InheritDepth(base - 1)
	if err != nil || depth >= MaxInheritDepth {
		return plan, false, err
	}
	prev, err := parent.StateAt(base - 1)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrEmpty) {
		return plan, false, nil
	}
	if err != nil {
		return plan, false, err
	}
	resolved, err := l.opts.OnSegmentOpen(prev, nil)
	if err != nil {
		return plan, false, err
	}
	return plan, same(full, resolved), nil
}

func (l *Log) inheritPlanHolds(plan InheritPlan) bool {
	if l.readOnly || l.inherits != 0 || len(l.sealed) != plan.sealed {
		return false
	}
	if plan.active {
		return l.active != nil && l.active.Path() == plan.path && l.active.Count() == plan.count
	}
	return len(l.sealed) > 0 && l.sealed[0].Path() == plan.path && l.sealed[0].LastIndex()-l.sealed[0].BaseIndex()+1 == plan.count
}

func (l *Log) InheritOwnWatermark(same func(a, b []byte) bool) (int64, error) {
	plan, ok, err := l.PlanInheritOwnWatermark(same)
	if err != nil || !ok {
		return 0, err
	}
	return l.ApplyInheritPlan(plan)
}

func (l *Log) ApplyInheritPlan(plan InheritPlan) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.inheritPlanHolds(plan) {
		return 0, nil
	}
	before, err := os.Stat(plan.path)
	if err != nil {
		return 0, err
	}
	if err := writeIndexFile(l.dir, inheritsName, l.forkBase); err != nil {
		return 0, err
	}
	l.setInherits(l.forkBase)
	l.inherited.Store(nil)
	for _, ss := range l.sealed {
		if err := ss.close(); err != nil {
			return 0, err
		}
	}
	if l.active != nil {
		if err := l.active.Close(); err != nil {
			return 0, err
		}
	}
	l.sealed, l.active = nil, nil
	if err := l.rewriteSegmentWith(plan.path, l.forkBase, plan.count, []byte(`{}`)); err != nil {
		return 0, err
	}
	if err := l.loadSegments(); err != nil {
		return 0, err
	}
	after, err := os.Stat(plan.path)
	if err != nil {
		return 0, err
	}
	return before.Size() - after.Size(), nil
}
