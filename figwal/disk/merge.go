package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jack-work/figaro/figwal/segment"
)

type Merger func(state []byte) (Merging, error)

type Merging interface {
	Pass(record []byte) error
	Add(record []byte) error
	Net() (record []byte, err error)
}

type MergePins struct {
	Versions []uint64
	From     uint64
}

func (p MergePins) Hold(version uint64) bool { return p.HoldAny(version, version) }

func (p MergePins) HoldAny(first, last uint64) bool {
	if p.From > 0 && last >= p.From {
		return true
	}
	i, _ := slices.BinarySearch(p.Versions, first)
	return i < len(p.Versions) && p.Versions[i] <= last
}

type MergePlan struct {
	First, Last uint64
	Segments    int
	Before      int64
	After       int64
	Versions    uint64
	path        string
	joined      []*sealedSeg
	header      []byte
	records     []mergedRecord
}

type mergedRecord struct {
	first, last uint64
	payload     []byte
}

func (p *MergePlan) Holds(version uint64) bool {
	for _, r := range p.records {
		if version >= r.first && version <= r.last {
			return r.first != r.last
		}
	}
	return false
}

const mergeSuffix = ".merge"

var mergeSteps atomic.Pointer[func(dir, step string)]

func ObserveMergeSteps(f func(dir, step string)) (stop func()) {
	mergeSteps.Store(&f)
	return func() { mergeSteps.Store(nil) }
}

func (l *Log) mergeable() []*sealedSeg {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if _, runs := l.codec.(segment.RunCodec); !runs || l.absent || l.opts.OnSegmentOpen == nil || len(l.sealed) == 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(l.sealed[:len(l.sealed)-1]), func(ss *sealedSeg) bool {
		return ss.hole || ss.base < l.forkBase
	})
}

func (l *Log) InheritedPin() (uint64, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.inherits - 1, l.inherits > 1
}

func (l *Log) MergeAll(pins MergePins, begin Merger, take func(*MergePlan) (goOn bool, err error)) error {
	l.warmInherited()
	closed := l.mergeable()
	for i := 0; i < len(closed); {
		n := 1
		for i+n < len(closed) && closed[i+n].base == closed[i+n-1].last+1 && !pins.HoldAny(closed[i+n].base, closed[i+n].last) {
			n++
		}
		plan, err := l.planMerge(closed[i], closed[i+1:i+n], pins, begin)
		if err != nil {
			return err
		}
		if plan != nil {
			if goOn, err := take(plan); err != nil || !goOn {
				return err
			}
		}
		i += n
	}
	return nil
}

func (l *Log) planMerge(first *sealedSeg, joined []*sealedSeg, pins MergePins, begin Merger) (*MergePlan, error) {
	s, err := l.openForMerge(first)
	if s == nil || err != nil {
		return nil, err
	}
	defer s.Close()
	covered := s.LastIndex()
	if len(joined) == 0 && covered == first.last && !foldsAny(s.Runs(), pins) {
		return nil, nil
	}
	state, err := l.headerOf(s)
	if err != nil {
		return nil, err
	}
	m, err := begin(state)
	if err != nil {
		return nil, err
	}
	b := &planBuilder{m: m, pins: pins, plan: &MergePlan{
		First: first.base, Last: first.last, Segments: 1 + len(joined), Before: s.Size(),
		After: int64(len(s.Header())), path: s.Path(), header: s.Header(), joined: joined,
	}}
	if err := b.addSegment(s, first.base); err != nil {
		return nil, err
	}
	for _, ss := range joined {
		b.plan.Last = ss.last
		s, err := l.openForMerge(ss)
		if s == nil || err != nil {
			return nil, err
		}
		b.plan.Before += s.Size()
		if ss.last > covered {
			err = b.addSegment(s, covered+1)
		}
		if err = errors.Join(err, s.Close()); err != nil {
			return nil, err
		}
	}
	if err := b.closeRun(); err != nil {
		return nil, err
	}
	if b.plan.After >= b.plan.Before || b.next != b.plan.Last+1 {
		return nil, nil
	}
	return b.plan, nil
}

func foldsAny(runs []segment.Run, pins MergePins) bool {
	for i := 1; i < len(runs); i++ {
		if a, b := runs[i-1], runs[i]; !pins.Hold(a.Last) && !(b.Span() == 1 && pins.Hold(b.Last)) {
			return true
		}
	}
	return false
}

type planBuilder struct {
	m     Merging
	pins  MergePins
	plan  *MergePlan
	open  []segment.Run
	alone []byte
	next  uint64
}

func (b *planBuilder) addSegment(s *segment.Segment, from uint64) error {
	for _, r := range s.Runs() {
		if r.First < from {
			return fmt.Errorf("segment %s starts at %d, a merge has reached %d", s.Path(), r.First, from-1)
		}
		payload, err := s.ReadRunUncached(r)
		if err != nil {
			return err
		}
		if err := b.add(r, payload); err != nil {
			return fmt.Errorf("merge [%d, %d]: %w", r.First, r.Last, err)
		}
	}
	return nil
}

func (b *planBuilder) add(r segment.Run, payload []byte) error {
	held := b.pins.Hold(r.Last)
	if held && r.Span() == 1 {
		if err := b.closeRun(); err != nil {
			return err
		}
		if err := b.m.Pass(payload); err != nil {
			return err
		}
		b.put(r.First, r.Last, payload)
		return nil
	}
	if err := b.m.Add(payload); err != nil {
		return err
	}
	b.open, b.alone = append(b.open, r), payload
	if held {
		return b.closeRun()
	}
	return nil
}

func (b *planBuilder) closeRun() error {
	if len(b.open) == 0 {
		return nil
	}
	first, last, payload := b.open[0].First, b.open[len(b.open)-1].Last, b.alone
	net, err := b.m.Net()
	if err != nil {
		return err
	}
	if len(b.open) > 1 {
		payload = net
		b.plan.Versions += last - first + 1
	}
	b.put(first, last, payload)
	b.open, b.alone = nil, nil
	return nil
}

func (b *planBuilder) put(first, last uint64, payload []byte) {
	b.plan.records = append(b.plan.records, mergedRecord{first: first, last: last, payload: payload})
	b.plan.After += int64(len(payload))
	b.next = last + 1
}

func (l *Log) openForMerge(ss *sealedSeg) (*segment.Segment, error) {
	s, err := segment.OpenReadOnlyHeadered(ss.path, l.codec, ss.base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.Count() == 0 || s.LastIndex() < ss.last {
		s.Close()
		return nil, fmt.Errorf("segment %s holds %d versions, its name and the next say [%d, %d]", ss.path, s.Count(), ss.base, ss.last)
	}
	return s, nil
}

func (l *Log) headerOf(s *segment.Segment) ([]byte, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.headerLocked(s)
}

func (l *Log) WriteMerge(p *MergePlan) error {
	tmp := p.path + mergeSuffix
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s, err := segment.Create(tmp, l.codec, p.First, 0)
	if err != nil {
		return err
	}
	l.mergeReached("created")
	err = s.WriteHeader(p.header)
	for _, r := range p.records {
		if err != nil {
			break
		}
		_, err = s.AppendRun(r.last-r.first+1, r.payload)
	}
	l.mergeReached("written")
	if err == nil {
		err = s.Sync()
	}
	p.After = s.Size()
	if err = errors.Join(err, s.Close()); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	l.mergeReached("synced")
	return nil
}

func (l *Log) SwapMerge(p *MergePlan) (swapped bool, err error) {
	tmp := p.path + mergeSuffix
	if swapped, err = l.renameMerged(p, tmp); !swapped {
		return false, errors.Join(err, os.Remove(tmp))
	}
	l.mergeReached("renamed")
	if err := observedSyncDir(l.dir); err != nil {
		return true, err
	}
	l.mergeReached("dir synced")
	return true, nil
}

func (l *Log) renameMerged(p *MergePlan, tmp string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := slices.IndexFunc(l.sealed, func(ss *sealedSeg) bool { return ss.base == p.First })
	end := at + 1 + len(p.joined)
	if at < 0 || end >= len(l.sealed) || !slices.Equal(l.sealed[at+1:end], p.joined) || l.sealed[end-1].last != p.Last {
		return false, nil
	}
	if slices.ContainsFunc(l.sealed[at:end], func(ss *sealedSeg) bool { return ss.hole }) {
		return false, nil
	}
	err := l.sealed[at].close()
	if err := os.Rename(tmp, p.path); err != nil {
		return false, err
	}
	if len(p.joined) == 0 {
		return true, err
	}
	l.mergeReached("renamed over a joined run")
	if err := observedSyncDir(l.dir); err != nil {
		return true, err
	}
	whole := newSealed(p.First, p.Last, p.path)
	l.sealed = slices.Concat(l.sealed[:at], []*sealedSeg{whole}, l.sealed[end:])
	for _, ss := range p.joined {
		err = errors.Join(err, ss.close(), os.Remove(ss.path))
		l.mergeReached("joined segment removed")
	}
	return true, err
}

func (l *Log) DropMerge(p *MergePlan) error { return os.Remove(p.path + mergeSuffix) }

func (l *Log) SweepMergeLeftovers() error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), l.ext+mergeSuffix) {
			err = errors.Join(err, os.Remove(filepath.Join(l.dir, e.Name())))
		}
	}
	return err
}

func (l *Log) mergeReached(step string) {
	if at := mergeSteps.Load(); at != nil {
		(*at)(l.dir, step)
	}
}

func copyRuns(to, from *segment.Segment, keep uint64) error {
	for _, r := range from.Runs() {
		if r.First-from.BaseIndex() >= keep {
			return nil
		}
		if r.Last-from.BaseIndex() >= keep {
			return fmt.Errorf("%w: a cut at %d lies in [%d, %d]", ErrCompacted, from.BaseIndex()+keep, r.First, r.Last)
		}
		p, err := from.ReadRun(r)
		if err != nil {
			return err
		}
		if _, err := to.AppendRun(r.Span(), p); err != nil {
			return err
		}
	}
	return nil
}

func (l *Log) cutsNoRunLocked(fromIdx uint64) error {
	if n := len(l.sealed); n == 0 || fromIdx > l.sealed[n-1].last {
		return nil
	}
	for _, ss := range l.sealed {
		if ss.hole || ss.base >= fromIdx {
			continue
		}
		s, err := l.openSealed(ss)
		if err != nil {
			return err
		}
		if r, err := s.RunAt(fromIdx); err == nil && r.First < fromIdx {
			return fmt.Errorf("%w: a cut at %d lies in [%d, %d]", ErrCompacted, fromIdx, r.First, r.Last)
		}
	}
	return nil
}

func (l *Log) RunAt(idx uint64) (run segment.Run, payload []byte, err error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.parent != nil && idx < l.forkBase {
		return l.parent.RunAt(idx)
	}
	if l.isEmptyLocked() {
		return run, nil, ErrEmpty
	}
	s, err := l.findSegmentLocked(idx)
	if err != nil {
		return run, nil, err
	}
	if s == nil {
		return run, nil, ErrNotFound
	}
	if run, err = s.RunAt(idx); err != nil {
		return run, nil, err
	}
	payload, err = s.ReadRun(run)
	return run, payload, err
}
