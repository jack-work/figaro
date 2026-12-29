package segment

import (
	"errors"
	"fmt"
	"io"
	"sort"
)

type Run struct {
	First, Last uint64
	record      uint64
}

func (r Run) Span() uint64 { return r.Last - r.First + 1 }

var ErrNoRuns = errors.New("this codec cannot hold a run of versions in one record")

func frameRun(codec SegmentCodec, last, span uint64, payload []byte) ([]byte, error) {
	if span == 1 {
		return codec.Frame(last, payload)
	}
	c, ok := codec.(RunCodec)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoRuns, codec.Name())
	}
	return c.FrameRun(last, span, payload)
}

func scanRuns(codec SegmentCodec, r io.Reader, fn func(off int64, frameLen int, last, span uint64) error) error {
	if c, ok := codec.(RunCodec); ok {
		return c.ScanRuns(r, fn)
	}
	return codec.ScanFrames(r, func(off int64, frameLen int) error { return fn(off, frameLen, 0, 1) })
}

func (s *Segment) Count() uint64 {
	if n := len(s.ends); n > 0 {
		return s.ends[n-1]
	}
	return s.count
}

func (s *Segment) addRecord(offset int64, span uint64) {
	if span > 1 && s.ends == nil {
		s.ends = make([]uint64, s.count, s.count+1)
		for i := range s.ends {
			s.ends[i] = uint64(i) + 1
		}
	}
	if s.ends != nil {
		s.ends = append(s.ends, s.Count()+span)
	}
	s.offsets = append(s.offsets, offset)
	s.count++
}

func (s *Segment) spanOf(record uint64) uint64 {
	switch {
	case s.ends == nil:
		return 1
	case record == 0:
		return s.ends[0]
	}
	return s.ends[record] - s.ends[record-1]
}

func (s *Segment) runOf(i uint64) (uint64, error) {
	if i >= s.Count() {
		return 0, ErrOutOfRange
	}
	if s.ends == nil {
		return i, nil
	}
	return uint64(sort.Search(len(s.ends), func(r int) bool { return s.ends[r] > i })), nil
}

func (s *Segment) RunAt(idx uint64) (Run, error) {
	if idx < s.baseIndex {
		return Run{}, ErrOutOfRange
	}
	r, err := s.runOf(idx - s.baseIndex)
	if err != nil {
		return Run{}, err
	}
	return s.run(r), nil
}

func (s *Segment) run(record uint64) Run {
	last := s.baseIndex + record
	if s.ends != nil {
		last = s.baseIndex + s.ends[record] - 1
	}
	return Run{First: last - s.spanOf(record) + 1, Last: last, record: record}
}

func (s *Segment) Runs() []Run {
	out := make([]Run, s.count)
	for r := range out {
		out[r] = s.run(uint64(r))
	}
	return out
}

func (s *Segment) ReadRun(r Run) ([]byte, error) { return s.readRecord(r.record) }

func (s *Segment) ReadRunUncached(r Run) ([]byte, error) { return s.readRecordFile(r.record) }
