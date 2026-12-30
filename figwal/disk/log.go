package disk

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/figwal/segment"
)

const (
	defaultSegSize = 64 * 1024 * 1024
	segNameWidth   = 20
)

var (
	ErrOutOfOrder = errors.New("write index out of order")
	ErrNotFound   = errors.New("index not found")
	ErrEmpty      = errors.New("log is empty")
	// ErrNotHeaderMode is distinct so a caller can tell "no headers at all"
	// from "this index is not here".
	ErrNotHeaderMode = errors.New("log is not in header mode")
	ErrCodecMismatch = errors.New("log directory contains segments with a different codec")
	ErrReadOnly      = errors.New("log is read-only (branch point with child forks)")
	ErrAbsent        = errors.New("log directory does not exist")
	ErrForkMismatch  = errors.New(".fork base starts before the first segment")
	ErrBelowForkBase = errors.New("cut below the fork base: the prefix is the parent's")
)

type Options struct {
	SegmentSize int64                // 0 = default
	Codec       segment.SegmentCodec // nil = segment.BinaryCodec{}
	// MaxUnflushedBytes is used by the caching log wrapper, ignored here.
	MaxUnflushedBytes int64
	// Parent nil with a .fork marker makes Open auto-walk `..`; use a Store
	// to deduplicate parent instances across sibling forks.
	Parent *Log
	// OnSegmentOpen puts the log in header mode: every segment leads with an
	// opaque block-0 header, not part of the index, computed on each new
	// segment from the previous header (nil for the first) and the sealed
	// payloads. Stored verbatim; the fold lives in the caller.
	OnSegmentOpen   func(prevHeader []byte, sealed [][]byte) ([]byte, error)
	InheritByRef    bool
	MayBeAbsent     bool
	AfterNewSegment func(dir string)
	DefersDirSync   func(dir string) bool
	Unsynced        bool
}

type Log struct {
	mu          sync.RWMutex
	dir         string
	opts        Options
	codec       segment.SegmentCodec
	ext         string
	sealed      []*sealedSeg
	active      *segment.Segment
	parent      *Log // nil for root logs
	ownsParent  bool
	forkBase    uint64 // first index this log owns; 0 if not a fork
	readOnly    bool   // true when the dir has child subdirs (branch point)
	absent      bool
	inherits    uint64
	inheritsNow atomic.Uint64
	inherited   atomic.Pointer[[]byte]

	beforeSync func()
}

// SyncDir fsyncs a directory where the platform supports it.
func SyncDir(dir string) error { return observedSyncDir(dir) }

var dirSyncObserver atomic.Pointer[func(string)]

func ObserveDirSyncs(f func(dir string)) (stop func()) {
	dirSyncObserver.Store(&f)
	return func() { dirSyncObserver.Store(nil) }
}

func observedSyncDir(dir string) error {
	if f := dirSyncObserver.Load(); f != nil {
		(*f)(dir)
	}
	return syncDir(dir)
}

func (l *Log) syncDir() error {
	if l.opts.Unsynced {
		return nil
	}
	return observedSyncDir(l.dir)
}

func (l *Log) syncFile(s *segment.Segment) error {
	if l.opts.Unsynced {
		return nil
	}
	return s.Sync()
}

func (l *Log) writeIndexFile(name string, idx uint64) error {
	return writeIndexFileAs(l.dir, name, idx, !l.opts.Unsynced, !l.opts.Unsynced)
}

func Open(dir string, opts Options) (*Log, error) {
	if opts.SegmentSize == 0 {
		opts.SegmentSize = defaultSegSize
	}
	if opts.MayBeAbsent {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return openAbsent(dir, opts), nil
		} else if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	// Codec is detected from the on-disk extension; empty dirs default to binary.
	if opts.Codec == nil {
		detected, err := detectCodec(dir)
		if err != nil {
			return nil, err
		}
		if detected != nil {
			opts.Codec = detected
		} else {
			opts.Codec = segment.BinaryCodec{}
		}
	}
	// A leftover fork sentinel: refuse until an operator resolves it.
	if pending, err := hasForkPending(dir); err != nil {
		return nil, err
	} else if pending {
		return nil, fmt.Errorf("%w: %s", ErrForkPending, dir)
	}
	base, err := readForkMarker(dir)
	if err != nil {
		return nil, err
	}
	parent := opts.Parent
	ownsParent := false
	if parent == nil && base > 0 {
		// Auto-walk `..`, inheriting codec/segment options so the parent
		// reads its own files consistently.
		parentDir := filepath.Dir(dir)
		parentOpts := opts
		parentOpts.Parent = nil // walk fully up the chain
		p, err := Open(parentDir, parentOpts)
		if err != nil {
			return nil, fmt.Errorf("auto-open parent %q: %w", parentDir, err)
		}
		parent = p
		ownsParent = true
	}
	hasKids, err := hasSubdirs(dir)
	if err != nil {
		if ownsParent {
			_ = parent.Close()
		}
		return nil, err
	}
	l := &Log{
		dir:        dir,
		opts:       opts,
		codec:      opts.Codec,
		ext:        opts.Codec.FileExt(),
		parent:     parent,
		ownsParent: ownsParent,
		forkBase:   base,
		readOnly:   hasKids,
	}
	if inh, ok, ierr := readIndexFile(dir, inheritsName); ierr != nil {
		_ = l.Close()
		return nil, ierr
	} else if ok {
		l.setInherits(inh)
	}
	if err := l.loadSegments(); err != nil {
		_ = l.Close()
		return nil, err
	}
	if idx, pending, perr := readTruncatePending(dir); perr != nil {
		_ = l.Close()
		return nil, perr
	} else if pending && !l.readOnly {
		if err := l.truncateLocked(idx); err != nil {
			_ = l.Close()
			return nil, fmt.Errorf("finish planned truncate at %d: %w", idx, err)
		}
	}
	if base > 0 && len(l.sealed)+boolToInt(l.active != nil) > 0 {
		// Validate the on-disk first segment lines up with the marker.
		var firstBase uint64
		if len(l.sealed) > 0 {
			firstBase = l.sealed[0].BaseIndex()
		} else {
			firstBase = l.active.FirstIndex()
		}
		// A fork may own more than its base claims: absorbing an inherited
		// prefix (Detach) writes segments below it, and reads under the base
		// still delegate to the parent, which serves identical bytes. Only a
		// marker claiming data that starts later than it says is a defect.
		front, _, ferr := readIndexFile(dir, frontName)
		if ferr != nil {
			_ = l.Close()
			return nil, ferr
		}
		if firstBase > base && firstBase > front {
			_ = l.Close()
			return nil, fmt.Errorf("%w: marker=%d firstSegment=%d",
				ErrForkMismatch, base, firstBase)
		}
	}
	slog.Debug("log opened",
		"dir", dir,
		"codec", l.codec.Name(),
		"segmentSize", opts.SegmentSize,
		"sealed", len(l.sealed),
		"hasActive", l.active != nil,
		"readOnly", l.readOnly,
		"forkBase", l.forkBase,
		"hasParent", l.parent != nil)
	return l, nil
}

func openAbsent(dir string, opts Options) *Log {
	if opts.Codec == nil {
		opts.Codec = segment.BinaryCodec{}
	}
	return &Log{
		dir:      dir,
		opts:     opts,
		codec:    opts.Codec,
		ext:      opts.Codec.FileExt(),
		readOnly: true,
		absent:   true,
	}
}

func (l *Log) Absent() bool { return l.absent }

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (l *Log) Write(idx uint64, payload []byte) error {
	l.warmInherited()
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.absent {
		return fmt.Errorf("%w: %s", ErrAbsent, l.dir)
	}
	if l.readOnly {
		return fmt.Errorf("%w: %s", ErrReadOnly, l.dir)
	}
	// Recheck on disk: Fork applies its plan then Opens a new child, so a
	// live handle could otherwise keep writing to a now-frozen parent.
	if kids, err := hasSubdirs(l.dir); err != nil {
		return err
	} else if kids {
		l.readOnly = true
		return fmt.Errorf("%w: %s", ErrReadOnly, l.dir)
	}

	expected := l.lastIndexLocked() + 1
	if l.isEmptyLocked() {
		// Fresh log: first index is 1 for a root, forkBase for a fork.
		if l.forkBase > 0 {
			expected = l.forkBase
		} else {
			expected = 1
		}
	}
	if idx != expected {
		return fmt.Errorf("%w: got %d, want %d", ErrOutOfOrder, idx, expected)
	}

	if l.active == nil {
		if err := l.openActiveLocked(idx); err != nil {
			return err
		}
	}

	_, err := l.active.Append(payload)
	if errors.Is(err, segment.ErrFull) {
		if err := l.rotateLocked(idx); err != nil {
			return err
		}
		_, err = l.active.Append(payload)
	}
	return err
}

// Sync fsyncs the active segment. Write does not fsync on its own;
// callers batch writes and Sync at their durability points.
// The fsync runs outside mu; a rotation that seals and later closes the
// segment it captured fsynced that segment under mu first, so a closed
// file found here is already durable.
func (l *Log) Sync() error {
	l.mu.RLock()
	active := l.active
	l.mu.RUnlock()
	if active == nil {
		return nil
	}
	if l.beforeSync != nil {
		l.beforeSync()
	}
	err := l.syncFile(active)
	if err != nil && errors.Is(err, os.ErrClosed) {
		l.mu.RLock()
		rotated := l.active != active
		l.mu.RUnlock()
		if rotated {
			return nil
		}
	}
	return err
}

// Range iterates from `from` (clamped to FirstIndex) to LastIndex; fork
// prefixes are served from the parent chain.
func (l *Log) Range(from uint64, fn func(idx uint64, payload []byte) error) error {
	return l.rangeThrough(from, ^uint64(0), fn)
}

func (l *Log) rangeThrough(from, upTo uint64, fn func(idx uint64, payload []byte) error) error {
	if l.parent != nil && from < l.forkBase {
		if err := l.parent.rangeThrough(from, min(upTo, l.forkBase-1), fn); err != nil {
			return err
		}
		from = l.forkBase
	}
	if from > upTo {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.isEmptyLocked() {
		return nil
	}
	first := l.firstIndexLocked()
	last := min(l.lastIndexLocked(), upTo)
	if from < first {
		from = first
	}
	cur := from
	for cur <= last {
		s, err := l.findSegmentLocked(cur)
		if err != nil {
			return err
		}
		if s == nil {
			return ErrNotFound
		}
		segEnd := s.LastIndex()
		if segEnd > last {
			segEnd = last
		}
		for i := cur; i <= segEnd; i++ {
			payload, err := s.ReadIndex(i - s.BaseIndex())
			if err != nil {
				return err
			}
			if err := fn(i, payload); err != nil {
				return err
			}
		}
		cur = segEnd + 1
	}
	return nil
}

// ScanFromEnd iterates descending from `from` (or the tail when past it);
// fork prefixes continue through the parent chain.
func (l *Log) ScanFromEnd(from uint64, fn func(idx uint64, payload []byte) error) error {
	l.mu.RLock()
	if l.parent != nil && from < l.forkBase {
		parent := l.parent
		l.mu.RUnlock()
		return parent.ScanFromEnd(from, fn)
	}
	if !l.isEmptyLocked() {
		first := l.firstIndexLocked()
		idx := l.lastIndexLocked()
		if from < idx {
			idx = from
		}
		for idx >= first {
			s, err := l.findSegmentLocked(idx)
			if err != nil {
				l.mu.RUnlock()
				return err
			}
			if s == nil {
				l.mu.RUnlock()
				return ErrNotFound
			}
			payload, err := s.ReadIndex(idx - s.BaseIndex())
			if err != nil {
				l.mu.RUnlock()
				return err
			}
			if err := fn(idx, payload); err != nil {
				l.mu.RUnlock()
				return err
			}
			if idx == first {
				break
			}
			idx--
		}
	}
	parent := l.parent
	parentFrom := uint64(0)
	if parent != nil && l.forkBase > 0 {
		parentFrom = l.forkBase - 1
	}
	l.mu.RUnlock()
	if parent != nil {
		return parent.ScanFromEnd(parentFrom, fn)
	}
	return nil
}

// TruncateFront removes whole sealed segments below beforeIdx; partial
// segments and the active one are left intact.
func (l *Log) TruncateFront(beforeIdx uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sealed) == 0 {
		return nil
	}
	if l.forkBase > 0 {
		if err := l.recordFrontLocked(beforeIdx); err != nil {
			return err
		}
	}
	kept := make([]*sealedSeg, 0, len(l.sealed))
	dropped := 0
	for _, ss := range l.sealed {
		if ss.LastIndex() < beforeIdx && !l.holdsInheritedState(ss.BaseIndex(), ss.LastIndex()) {
			if err := ss.close(); err != nil {
				return err
			}
			if err := os.Remove(ss.Path()); err != nil {
				return err
			}
			dropped++
			continue
		}
		kept = append(kept, ss)
	}
	l.sealed = kept
	if dropped == 0 {
		return nil
	}
	slog.Info("log truncated",
		"dir", l.dir,
		"beforeIdx", beforeIdx,
		"droppedSegments", dropped,
		"remainingSealed", len(l.sealed))
	return l.syncDir()
}

func (l *Log) recordFrontLocked(beforeIdx uint64) error {
	var front uint64
	for _, ss := range l.sealed {
		if ss.LastIndex() >= beforeIdx {
			front = ss.BaseIndex()
			break
		}
	}
	if front == 0 && l.active != nil {
		front = l.active.BaseIndex()
	}
	if front <= l.forkBase {
		return nil
	}
	return l.writeIndexFile(frontName, front)
}

func (l *Log) Dir() string { return l.dir }

func (l *Log) Read(idx uint64) ([]byte, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	// Indices below this fork's range live in the parent.
	if l.parent != nil && idx < l.forkBase {
		return l.parent.Read(idx)
	}
	if l.isEmptyLocked() {
		return nil, ErrEmpty
	}
	s, err := l.findSegmentLocked(idx)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrNotFound
	}
	return s.ReadIndex(idx - s.BaseIndex())
}

// FirstIndex walks the parent chain.
func (l *Log) FirstIndex() uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.parent != nil && l.forkBase > 1 {
		if first := l.parent.FirstIndex(); first != 0 {
			return first
		}
	}
	return l.firstIndexLocked()
}

// LastIndex is the highest index in this log's own segments; a fork with no
// local entries reports forkBase-1.
func (l *Log) LastIndex() uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if last := l.lastIndexLocked(); last > 0 {
		return last
	}
	if l.forkBase > 0 {
		return l.forkBase - 1
	}
	return 0
}

func (l *Log) Hash(idx uint64) (string, error) {
	b, err := l.Read(idx)
	if err != nil {
		return "", err
	}
	return l.codec.Hash(b)
}

// HashPayload is cheaper than Hash when the caller holds the payload.
func (l *Log) HashPayload(payload []byte) (string, error) {
	return l.codec.Hash(payload)
}

// Parent is nil for a trunk.
func (l *Log) Parent() *Log { return l.parent }

// ForkBase is zero for a trunk.
func (l *Log) ForkBase() uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.forkBase
}

// AdoptAbsorbedPrefix is for a fork whose own segments already hold its
// whole prefix and whose .fork now says base=1: it stops reading below its
// old base through the parent.
func (l *Log) AdoptAbsorbedPrefix() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forkBase = 1
}

// IsReadOnly reports whether this log is a frozen branch point.
func (l *Log) IsReadOnly() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.readOnly
}

// HeaderAt is the opaque block-0 header of the segment holding idx (the
// watermark, in reducible use), walking the parent chain as Read does. Nil
// for a header-less log.
func (l *Log) HeaderAt(idx uint64) ([]byte, error) {
	l.warmInherited()
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.parent != nil && idx < l.forkBase {
		return l.parent.HeaderAt(idx)
	}
	if l.isEmptyLocked() {
		return nil, ErrEmpty
	}
	s, err := l.findSegmentLocked(idx)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrNotFound
	}
	return l.headerLocked(s)
}

// SegmentHeaderAt returns the header together with that segment's base
// index, both read from the same segment under one lock; it walks the parent
// chain as StateAt and Read do.
func (l *Log) SegmentHeaderAt(idx uint64) (header []byte, base uint64, err error) {
	l.warmInherited()
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.opts.OnSegmentOpen == nil {
		return nil, 0, fmt.Errorf("SegmentHeaderAt: log %q: %w", l.dir, ErrNotHeaderMode)
	}
	if l.parent != nil && idx < l.forkBase {
		return l.parent.SegmentHeaderAt(idx)
	}
	if l.isEmptyLocked() {
		return nil, 0, ErrEmpty
	}
	s, serr := l.findSegmentLocked(idx)
	if serr != nil {
		return nil, 0, serr
	}
	if s == nil {
		return nil, 0, ErrNotFound
	}
	h, err := l.headerLocked(s)
	return h, s.BaseIndex(), err
}

// StateAt folds the watermark of idx's segment with that segment's entries
// through idx, via OnSegmentOpen; it walks the parent chain as Read does.
func (l *Log) StateAt(idx uint64) ([]byte, error) {
	l.warmInherited()
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.stateAtLocked(idx)
}

func (l *Log) stateAtLocked(idx uint64) ([]byte, error) {
	if l.opts.OnSegmentOpen == nil {
		return nil, fmt.Errorf("StateAt: log %q is not in header mode", l.dir)
	}
	if l.parent != nil && idx < l.forkBase {
		return l.parent.StateAt(idx)
	}
	s, err := l.findSegmentLocked(idx)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrNotFound
	}
	sealed, err := payloadsThrough(s, idx)
	if err != nil {
		return nil, err
	}
	header, err := l.headerLocked(s)
	if err != nil {
		return nil, err
	}
	return l.opts.OnSegmentOpen(header, sealed)
}

// SegmentBaseIndexes lists this log's own segments' bases, sealed then
// active; it does not walk the parent chain.
func (l *Log) SegmentBaseIndexes() []uint64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]uint64, 0, len(l.sealed)+1)
	for _, ss := range l.sealed {
		out = append(out, ss.BaseIndex())
	}
	if l.active != nil && l.active.Count() > 0 {
		out = append(out, l.active.BaseIndex())
	}
	return out
}

func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var errs []error
	for _, ss := range l.sealed {
		if err := ss.close(); err != nil {
			errs = append(errs, err)
		}
	}
	if l.active != nil {
		if err := l.active.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if l.ownsParent && l.parent != nil {
		if err := l.parent.Close(); err != nil {
			errs = append(errs, err)
		}
		l.parent = nil
		l.ownsParent = false
	}
	return errors.Join(errs...)
}

func (l *Log) openActiveLocked(baseIndex uint64) error {
	path := filepath.Join(l.dir, l.segName(baseIndex))
	s, err := segment.Create(path, l.codec, baseIndex, l.opts.SegmentSize)
	if err != nil {
		return err
	}
	if err := l.beginActiveLocked(s, baseIndex); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func (l *Log) beginActiveLocked(s *segment.Segment, baseIndex uint64) error {
	var err error
	if l.opts.OnSegmentOpen != nil {
		var prevHeader []byte
		var sealed [][]byte
		if n := len(l.sealed); n > 0 {
			prev, perr := l.openSealed(l.sealed[n-1])
			if perr != nil {
				s.Close()
				return perr
			}
			if prevHeader, err = l.headerLocked(prev); err != nil {
				s.Close()
				return err
			}
			sealed, err = segPayloads(prev)
			if err != nil {
				s.Close()
				return err
			}
		} else if l.forkFirst(baseIndex) {
			byRef, rerr := l.inheritByRefLocked(baseIndex)
			if rerr != nil {
				s.Close()
				return rerr
			}
			if !byRef {
				prevHeader, err = l.parent.StateAt(l.forkBase - 1)
				if err != nil {
					s.Close()
					return err
				}
			}
		}
		header, herr := l.opts.OnSegmentOpen(prevHeader, sealed)
		if herr != nil {
			s.Close()
			return herr
		}
		if l.inheritsAt(baseIndex) {
			header = []byte(`{}`)
		}
		if err := s.WriteHeader(header); err != nil {
			s.Close()
			return err
		}
	}
	if l.opts.DefersDirSync != nil && l.opts.DefersDirSync(l.dir) {
		l.active = s
		return nil
	}
	if err := l.syncDir(); err != nil {
		s.Close()
		return err
	}
	l.active = s
	if l.opts.AfterNewSegment != nil {
		l.opts.AfterNewSegment(l.dir)
	}
	return nil
}

func segPayloads(s *segment.Segment) ([][]byte, error) {
	if s.Count() == 0 {
		return nil, nil
	}
	return payloadsThrough(s, s.LastIndex())
}

func payloadsThrough(s *segment.Segment, idx uint64) ([][]byte, error) {
	var out [][]byte
	for _, r := range s.Runs() {
		if r.First > idx {
			break
		}
		if r.Last > idx {
			return nil, fmt.Errorf("%w: %d lies in [%d, %d]", ErrCompacted, idx, r.First, r.Last)
		}
		p, err := s.ReadRun(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (l *Log) rotateLocked(baseIndex uint64) error {
	if l.active != nil {
		if err := l.syncFile(l.active); err != nil {
			return err
		}
		slog.Info("segment rotated",
			"codec", l.codec.Name(),
			"sealedBase", l.active.BaseIndex(),
			"sealedLast", l.active.LastIndex(),
			"newBase", baseIndex)
		l.sealed = append(l.sealed, wrapOpen(l.active))
		l.active = nil
		l.closeOlderSealedLocked()
	}
	return l.openActiveLocked(baseIndex)
}

func (l *Log) closeOlderSealedLocked() {
	for _, ss := range l.sealed[:len(l.sealed)-1] {
		if ss.loaded() == nil {
			continue
		}
		if err := ss.close(); err != nil {
			slog.Warn("close a sealed segment", "path", ss.path, "err", err)
		}
	}
}

func (l *Log) isEmptyLocked() bool {
	if len(l.sealed) > 0 {
		return false
	}
	return l.active == nil || l.active.Count() == 0
}

func (l *Log) firstIndexLocked() uint64 {
	if len(l.sealed) > 0 {
		return l.sealed[0].BaseIndex()
	}
	if l.active != nil && l.active.Count() > 0 {
		return l.active.FirstIndex()
	}
	return 0
}

func (l *Log) lastIndexLocked() uint64 {
	if l.active != nil && l.active.Count() > 0 {
		return l.active.LastIndex()
	}
	if n := len(l.sealed); n > 0 {
		return l.sealed[n-1].LastIndex()
	}
	return 0
}

// findSegmentLocked routes idx to its segment, opening a sealed one on
// demand. The routing itself needs no open: a segment file is named for its
// base index, so the bases alone say which file holds which record.
func (l *Log) findSegmentLocked(idx uint64) (*segment.Segment, error) {
	if ss, ok := l.sealedFor(idx); ok {
		return l.openSealed(ss)
	}
	if l.active != nil && l.active.Count() > 0 &&
		idx >= l.active.FirstIndex() && idx <= l.active.LastIndex() {
		return l.active, nil
	}
	return nil, nil
}

// known segment extensions, used to detect codec mismatch in a directory.
var knownExts = []string{".seg", ".jsonl"}

// detectCodec returns (nil, nil) for a dir with no segment files, and
// ErrCodecMismatch when both extensions are present.
func detectCodec(dir string) (segment.SegmentCodec, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var seenBinary, seenJSONL bool
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".seg") {
			seenBinary = true
		}
		if strings.HasSuffix(name, ".jsonl") {
			seenJSONL = true
		}
	}
	if seenBinary && seenJSONL {
		return nil, fmt.Errorf("%w: dir %s has both .seg and .jsonl segments",
			ErrCodecMismatch, dir)
	}
	if seenBinary {
		return segment.BinaryCodec{}, nil
	}
	if seenJSONL {
		return segment.JSONLCodec{}, nil
	}
	return nil, nil
}

func (l *Log) loadSegments() error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	var bases []uint64
	holes := map[uint64]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if seg, ok := isHoleName(name, l.ext); ok {
			base, err := parseSegName(seg, l.ext)
			if err != nil {
				return fmt.Errorf("bad hole name %q: %w", name, err)
			}
			holes[base] = true
			continue
		}
		if !strings.HasSuffix(name, l.ext) {
			for _, other := range knownExts {
				if other != l.ext && strings.HasSuffix(name, other) {
					return fmt.Errorf("%w: found %s in %s log",
						ErrCodecMismatch, name, l.codec.Name())
				}
			}
			continue
		}
		base, err := parseSegName(name, l.ext)
		if err != nil {
			return fmt.Errorf("bad segment name %q: %w", name, err)
		}
		bases = append(bases, base)
	}
	for base := range holes {
		if slices.Contains(bases, base) {
			if err := os.Remove(filepath.Join(l.dir, l.segName(base))); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("finish dropping segment %d: %w", base, err)
			}
			continue
		}
		bases = append(bases, base)
	}
	sort.Slice(bases, func(i, j int) bool { return bases[i] < bases[j] })
	// Only the NEWEST segment is opened: it is the one that takes appends and
	// the only one that can carry a torn tail. The sealed ones are recorded
	// by name and opened when a read lands in them. A sealed segment's range
	// is [base_i, base_{i+1} - 1], which the names alone give.
	for i, base := range bases {
		path := filepath.Join(l.dir, l.segName(base))
		if i == len(bases)-1 {
			var s *segment.Segment
			var err error
			if l.opts.OnSegmentOpen != nil {
				s, err = segment.OpenHeadered(path, l.codec, base, l.opts.SegmentSize)
			} else {
				s, err = segment.Open(path, l.codec, base, l.opts.SegmentSize)
			}
			if err != nil {
				return fmt.Errorf("open active segment %d: %w", base, err)
			}
			l.active = s
			break
		}
		ss := newSealed(base, bases[i+1]-1, path)
		ss.hole = holes[base]
		l.sealed = append(l.sealed, ss)
	}
	return l.reseedEmptyActiveHeader()
}

// reseedEmptyActiveHeader repairs a crash artifact: a rotation can die
// between creating the next active segment and writing its watermark
// header, leaving a zero-frame file. Without the header, the next
// append's record would be misread as the watermark on a later open,
// silently swallowing it and shifting every subsequent index down one.
func (l *Log) reseedEmptyActiveHeader() error {
	if l.opts.OnSegmentOpen == nil || l.active == nil || l.readOnly ||
		l.active.Count() != 0 || l.active.Size() != 0 || l.active.ReadOnly() {
		return nil
	}
	var prevHeader []byte
	var sealed [][]byte
	if n := len(l.sealed); n > 0 {
		prev, err := l.openSealed(l.sealed[n-1])
		if err != nil {
			return err
		}
		if prevHeader, err = l.headerLocked(prev); err != nil {
			return err
		}
		sealed, err = segPayloads(prev)
		if err != nil {
			return err
		}
	} else if l.forkFirst(l.active.BaseIndex()) && !l.inheritsAt(l.active.BaseIndex()) {
		var err error
		if prevHeader, err = l.parent.StateAt(l.forkBase - 1); err != nil {
			return err
		}
	}
	header, err := l.opts.OnSegmentOpen(prevHeader, sealed)
	if err != nil {
		return err
	}
	if l.inheritsAt(l.active.BaseIndex()) {
		header = []byte(`{}`)
	}
	if err := l.active.WriteHeader(header); err != nil {
		return err
	}
	if err := l.syncFile(l.active); err != nil {
		return err
	}
	slog.Warn("log repaired headerless active segment",
		"dir", l.dir, "base", l.active.BaseIndex())
	return nil
}

func (l *Log) segName(base uint64) string {
	return fmt.Sprintf("%0*d%s", segNameWidth, base, l.ext)
}

func parseSegName(name, ext string) (uint64, error) {
	stem := strings.TrimSuffix(name, ext)
	return strconv.ParseUint(stem, 10, 64)
}

// DropPayloadCache releases the payload blocks of every segment this log
// owns; the log stays open and serves reads from its files.
func (l *Log) DropPayloadCache() {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, ss := range l.sealed {
		if s := ss.loaded(); s != nil {
			s.DropCache()
		}
	}
	if l.active != nil {
		l.active.DropCache()
	}
}

const (
	truncatePendingName = ".truncate-pending"
	frontName           = ".front"
)

// The cut is planned on disk first and Open finishes a planned cut, so a
// crash shows either the old tail or the cut.
func (l *Log) TruncateFrom(fromIdx uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.readOnly {
		return fmt.Errorf("%w: %s", ErrReadOnly, l.dir)
	}
	if l.forkBase > 0 && fromIdx < l.forkBase {
		return fmt.Errorf("%w: cut %d, fork base %d", ErrBelowForkBase, fromIdx, l.forkBase)
	}
	if l.isEmptyLocked() || fromIdx > l.lastIndexLocked() {
		return nil
	}
	if err := l.cutsNoRunLocked(fromIdx); err != nil {
		return err
	}
	if err := writeTruncatePending(l.dir, fromIdx); err != nil {
		return err
	}
	return l.truncateLocked(fromIdx)
}

func (l *Log) truncateLocked(fromIdx uint64) error {
	if !l.isEmptyLocked() && fromIdx <= l.lastIndexLocked() {
		type seg struct {
			base uint64
			path string
		}
		var segs []seg
		for _, ss := range l.sealed {
			segs = append(segs, seg{ss.BaseIndex(), ss.Path()})
			if err := ss.close(); err != nil {
				return err
			}
		}
		if l.active != nil {
			segs = append(segs, seg{l.active.BaseIndex(), l.active.Path()})
			if err := l.active.Close(); err != nil {
				return err
			}
		}
		l.sealed, l.active = nil, nil
		dropped := 0
		for i := len(segs) - 1; i >= 0; i-- {
			s := segs[i]
			if s.base >= fromIdx {
				if err := os.Remove(s.path); err != nil {
					return err
				}
				if err := l.syncDir(); err != nil {
					return err
				}
				dropped++
				continue
			}
			if err := l.rewriteSegment(s.path, s.base, fromIdx-s.base); err != nil {
				return err
			}
			break
		}
		slog.Info("log truncated from", "dir", l.dir, "fromIdx", fromIdx, "droppedSegments", dropped)
		if err := l.loadSegments(); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(l.dir, truncatePendingName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return l.syncDir()
}

func (l *Log) rewriteSegment(path string, base, keep uint64) error {
	return l.rewriteSegmentWith(path, base, keep, nil)
}

func (l *Log) rewriteSegmentWith(path string, base, keep uint64, header []byte) error {
	headered := l.opts.OnSegmentOpen != nil
	var (
		old *segment.Segment
		err error
	)
	if headered {
		old, err = segment.OpenReadOnlyHeadered(path, l.codec, base)
	} else {
		old, err = segment.OpenReadOnly(path, l.codec, base)
	}
	if err != nil {
		return err
	}
	defer old.Close()
	tmp := path + ".cut"
	_ = os.Remove(tmp)
	fresh, err := segment.Create(tmp, l.codec, base, 0)
	if err != nil {
		return err
	}
	if headered {
		if header == nil {
			header = old.Header()
		}
		if err := fresh.WriteHeader(header); err != nil {
			fresh.Close()
			return err
		}
	}
	if err := copyRuns(fresh, old, keep); err != nil {
		fresh.Close()
		return err
	}
	if err := l.syncFile(fresh); err != nil {
		fresh.Close()
		return err
	}
	if err := fresh.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return l.syncDir()
}

func writeTruncatePending(dir string, fromIdx uint64) error {
	return writeIndexFile(dir, truncatePendingName, fromIdx)
}

func readTruncatePending(dir string) (uint64, bool, error) {
	return readIndexFile(dir, truncatePendingName)
}

func writeIndexFile(dir, name string, idx uint64) error {
	return writeIndexFileAs(dir, name, idx, true, true)
}

func writeIndexFileAs(dir, name string, idx uint64, syncFile, syncDir bool) error {
	path := filepath.Join(dir, name)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strconv.FormatUint(idx, 10)); err != nil {
		f.Close()
		return err
	}
	if syncFile {
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if !syncDir {
		return nil
	}
	return observedSyncDir(dir)
}

func readIndexFile(dir, name string) (uint64, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	idx, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", name, err)
	}
	return idx, true, nil
}
