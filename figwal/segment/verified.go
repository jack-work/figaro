package segment

import (
	"container/list"
	"slices"
	"sync"
)

var testFullScan func(path string)

const verifiedCap = 4096

type verified struct {
	path      string
	size      int64
	mtime     int64
	count     uint64
	headerEnd int64
	offsets   []int64
}

var verifiedSegments = struct {
	sync.Mutex
	byPath map[string]*list.Element
	lru    *list.List
}{byPath: map[string]*list.Element{}, lru: list.New()}

func rememberVerified(v verified) {
	verifiedSegments.Lock()
	defer verifiedSegments.Unlock()
	if el, ok := verifiedSegments.byPath[v.path]; ok {
		el.Value = &v
		verifiedSegments.lru.MoveToFront(el)
		return
	}
	verifiedSegments.byPath[v.path] = verifiedSegments.lru.PushFront(&v)
	for verifiedSegments.lru.Len() > verifiedCap {
		old := verifiedSegments.lru.Back()
		verifiedSegments.lru.Remove(old)
		delete(verifiedSegments.byPath, old.Value.(*verified).path)
	}
}

func recallVerified(path string) (verified, bool) {
	verifiedSegments.Lock()
	defer verifiedSegments.Unlock()
	el, ok := verifiedSegments.byPath[path]
	if !ok {
		return verified{}, false
	}
	verifiedSegments.lru.MoveToFront(el)
	return *el.Value.(*verified), true
}

func (s *Segment) markVerified() {
	if s.poisoned {
		return
	}
	fi, err := s.f.Stat()
	if err != nil || fi.Size() != s.size {
		return
	}
	rememberVerified(verified{
		path: s.path, size: s.size, mtime: fi.ModTime().UnixNano(),
		count: s.count, headerEnd: s.headerLen, offsets: slices.Clone(s.offsets),
	})
}

func (s *Segment) recoverVerified() bool {
	v, ok := recallVerified(s.path)
	if !ok || s.hasHeader != (v.headerEnd > 0) {
		return false
	}
	fi, err := s.f.Stat()
	if err != nil || fi.Size() != v.size || fi.ModTime().UnixNano() != v.mtime {
		return false
	}
	if v.headerEnd > 0 {
		payload, _, herr := s.codec.ReadFrame(s.f, 0, v.headerEnd)
		if herr != nil {
			return false
		}
		s.header, s.headerLen = payload, v.headerEnd
	}
	s.offsets, s.count, s.size = slices.Clone(v.offsets), v.count, v.size
	return true
}
