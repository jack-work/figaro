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

func (l *Log) headerLocked(s *segment.Segment) ([]byte, error) {
	if !l.inheritsAt(s.BaseIndex()) {
		return s.Header(), nil
	}
	if h := l.inherited.Load(); h != nil {
		return *h, nil
	}
	prev, err := l.stateAtLocked(l.inherits - 1)
	if errors.Is(err, ErrNotFound) && l.parent != nil {
		prev, err = l.parent.StateAt(l.inherits - 1)
	}
	if err != nil {
		return nil, err
	}
	h, err := l.opts.OnSegmentOpen(prev, nil)
	if err != nil {
		return nil, err
	}
	l.inherited.Store(&h)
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
		l.inherits = base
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
	l.inherits = 0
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

func (l *Log) InheritOwnWatermark(same func(a, b []byte) bool) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.opts.InheritByRef || l.opts.OnSegmentOpen == nil || l.parent == nil || l.forkBase <= 1 || l.readOnly || l.inherits != 0 {
		return 0, nil
	}
	var (
		path  string
		count uint64
		s     *segment.Segment
		err   error
	)
	switch {
	case len(l.sealed) > 0:
		if l.sealed[0].BaseIndex() != l.forkBase || l.sealed[0].hole {
			return 0, nil
		}
		if s, err = l.openSealed(l.sealed[0]); err != nil {
			return 0, err
		}
		path = l.sealed[0].Path()
	case l.active != nil:
		if l.active.BaseIndex() != l.forkBase {
			return 0, nil
		}
		s, path = l.active, l.active.Path()
	default:
		return 0, nil
	}
	count = s.Count()
	full := s.Header()
	depth, err := l.parent.InheritDepth(l.forkBase - 1)
	if err != nil || depth >= MaxInheritDepth {
		return 0, err
	}
	prev, err := l.parent.StateAt(l.forkBase - 1)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrEmpty) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	resolved, err := l.opts.OnSegmentOpen(prev, nil)
	if err != nil {
		return 0, err
	}
	if !same(full, resolved) {
		return 0, nil
	}
	placeholder := []byte(`{}`)
	before, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if err := writeIndexFile(l.dir, inheritsName, l.forkBase); err != nil {
		return 0, err
	}
	l.inherits = l.forkBase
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
	if err := l.rewriteSegmentWith(path, l.forkBase, count, placeholder); err != nil {
		return 0, err
	}
	if err := l.loadSegments(); err != nil {
		return 0, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return before.Size() - after.Size(), nil
}
