package segment

import (
	"container/list"
	"os"
	"slices"
	"sync"
)

var testFullScan func(path string)

var verifiedCapBytes int64 = 32 << 20

type fileStamp struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64
}

type verified struct {
	path      string
	stamp     fileStamp
	count     uint64
	headerEnd int64
	offsets   []int64
	ends      []uint64
}

func (a fileStamp) matches(b fileStamp) bool {
	return a.dev == b.dev && a.ino == b.ino && a.size == b.size && a.mtime == b.mtime && a.ctime == b.ctime
}

func (v *verified) bytes() int64 {
	return int64(len(v.offsets)+len(v.ends))*8 + int64(len(v.path)) + 96
}

var verifiedSegments = struct {
	sync.Mutex
	byPath map[string]*list.Element
	lru    *list.List
	bytes  int64
}{byPath: map[string]*list.Element{}, lru: list.New()}

func rememberVerified(v *verified) {
	verifiedSegments.Lock()
	defer verifiedSegments.Unlock()
	if el, ok := verifiedSegments.byPath[v.path]; ok {
		verifiedSegments.bytes -= el.Value.(*verified).bytes()
		el.Value = v
		verifiedSegments.lru.MoveToFront(el)
	} else {
		verifiedSegments.byPath[v.path] = verifiedSegments.lru.PushFront(v)
	}
	verifiedSegments.bytes += v.bytes()
	for verifiedSegments.bytes > verifiedCapBytes && verifiedSegments.lru.Len() > 0 {
		forgetLocked(verifiedSegments.lru.Back())
	}
}

func forgetLocked(el *list.Element) {
	v := el.Value.(*verified)
	verifiedSegments.lru.Remove(el)
	delete(verifiedSegments.byPath, v.path)
	verifiedSegments.bytes -= v.bytes()
}

func recallVerified(path string) (*verified, bool) {
	verifiedSegments.Lock()
	defer verifiedSegments.Unlock()
	el, ok := verifiedSegments.byPath[path]
	if !ok {
		return nil, false
	}
	verifiedSegments.lru.MoveToFront(el)
	return el.Value.(*verified), true
}

type Stamp = fileStamp

func StampOf(fi os.FileInfo) (Stamp, bool) { return stampOf(fi) }

func (a Stamp) Same(b Stamp) bool { return a.matches(b) }

func (s *Segment) markVerified() {
	fi, err := s.f.Stat()
	if err != nil || fi.Size() != s.size {
		return
	}
	stamp, ok := stampOf(fi)
	if !ok {
		return
	}
	rememberVerified(&verified{
		path: s.path, stamp: stamp,
		count: s.count, headerEnd: s.headerLen, offsets: slices.Clone(s.offsets), ends: slices.Clone(s.ends),
	})
}

func (s *Segment) recoverVerified() bool {
	v, ok := recallVerified(s.path)
	if !ok || s.hasHeader != (v.headerEnd > 0) {
		return false
	}
	fi, err := s.f.Stat()
	if err != nil {
		return false
	}
	if stamp, ok := stampOf(fi); !ok || !stamp.matches(v.stamp) {
		return false
	}
	if v.headerEnd > 0 {
		payload, _, herr := s.codec.ReadFrame(s.f, 0, v.headerEnd)
		if herr != nil {
			return false
		}
		s.header, s.headerLen = payload, v.headerEnd
	}
	s.offsets, s.ends, s.count, s.size = slices.Clone(v.offsets), slices.Clone(v.ends), v.count, v.stamp.size
	return true
}
