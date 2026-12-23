package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/figwal/segment"
)

type sealedSeg struct {
	base uint64
	last uint64
	path string
	hole bool

	mu  sync.Mutex
	seg atomic.Pointer[segment.Segment]
	err error
}

func newSealed(base, last uint64, path string) *sealedSeg {
	return &sealedSeg{base: base, last: last, path: path}
}

func wrapOpen(s *segment.Segment) *sealedSeg {
	ss := &sealedSeg{base: s.BaseIndex(), path: s.Path()}
	ss.last = s.BaseIndex()
	if s.Count() > 0 {
		ss.last = s.LastIndex()
	}
	ss.seg.Store(s)
	return ss
}

func (ss *sealedSeg) BaseIndex() uint64 { return ss.base }
func (ss *sealedSeg) LastIndex() uint64 { return ss.last }
func (ss *sealedSeg) Path() string      { return ss.path }

func (ss *sealedSeg) loaded() *segment.Segment { return ss.seg.Load() }

func (ss *sealedSeg) open(codec segment.SegmentCodec, headered bool) (*segment.Segment, error) {
	if s := ss.seg.Load(); s != nil {
		return s, nil
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if s := ss.seg.Load(); s != nil {
		return s, nil
	}
	if ss.err != nil {
		return nil, ss.err
	}
	var s *segment.Segment
	var err error
	if headered {
		s, err = segment.OpenReadOnlyHeadered(ss.path, codec, ss.base)
	} else {
		s, err = segment.OpenReadOnly(ss.path, codec, ss.base)
	}
	if err != nil {
		var passing *fs.PathError
		if !errors.As(err, &passing) {
			ss.err = err
		}
		return nil, err
	}
	ss.seg.Store(s)
	return s, nil
}

func (ss *sealedSeg) close() error {
	if s := ss.seg.Swap(nil); s != nil {
		return s.Close()
	}
	return nil
}

func (l *Log) sealedFor(idx uint64) (*sealedSeg, bool) {
	i := searchSealed(l.sealed, idx)
	if i < len(l.sealed) && idx >= l.sealed[i].base {
		return l.sealed[i], true
	}
	return nil, false
}

func searchSealed(sealed []*sealedSeg, idx uint64) int {
	lo, hi := 0, len(sealed)
	for lo < hi {
		mid := (lo + hi) / 2
		if sealed[mid].last >= idx {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

func (l *Log) openSealed(ss *sealedSeg) (*segment.Segment, error) {
	if ss.hole {
		return nil, fmt.Errorf("%w: [%d, %d] in %s", ErrCompacted, ss.base, ss.last, l.dir)
	}
	return ss.open(l.codec, l.opts.OnSegmentOpen != nil)
}
