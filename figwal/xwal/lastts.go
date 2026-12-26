package xwal

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/figwal/segment"
)

type lastTSRegistry struct {
	mu sync.Mutex
	m  atomic.Pointer[map[string]*nodeTS]
}

type nodeTS struct {
	ts       atomic.Int64
	hydrated atomic.Bool
	probing  sync.Mutex
}

func newLastTSRegistry() *lastTSRegistry {
	r := &lastTSRegistry{}
	empty := map[string]*nodeTS{}
	r.m.Store(&empty)
	return r
}

func (r *lastTSRegistry) counter(node string) *nodeTS {
	if n := (*r.m.Load())[node]; n != nil {
		return n
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := *r.m.Load()
	if n := cur[node]; n != nil {
		return n
	}
	next := make(map[string]*nodeTS, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	n := &nodeTS{}
	next[node] = n
	r.m.Store(&next)
	return n
}

func mergeMax(ts *atomic.Int64, v int64) {
	for {
		cur := ts.Load()
		if v <= cur || ts.CompareAndSwap(cur, v) {
			return
		}
	}
}

func (t *Trunks) LastTS(trunk TrunkID) int64 {
	key, ok := t.LastTSKey(trunk)
	if !ok {
		return 0
	}
	return t.LastTSAt(key)
}

func (t *Trunks) LastTSKey(trunk TrunkID) (string, bool) { return t.anchorOf(trunk) }

func (t *Trunks) StumpLastTSKey(name string) (string, bool) { return name, t.node(name) != nil }

func (t *Trunks) LastTSAt(key string) int64 { return t.lastTSOf(key) }

func (t *Trunks) lastTSOf(key string) int64 {
	n := t.ltsReg.counter(key)
	if n.hydrated.Load() {
		return n.ts.Load()
	}
	n.probing.Lock()
	defer n.probing.Unlock()
	if !n.hydrated.Load() {
		mergeMax(&n.ts, t.probeLastTS(key))
		n.hydrated.Store(true)
	}
	return n.ts.Load()
}

func (t *Trunks) probeLastTS(key string) int64 {
	codec, err := codecByName(t.cfg.Codec)
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(t.root)
	if err != nil {
		return 0
	}
	var max int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(t.root, e.Name(), fsName(key))
		if ts := tailFrameTS(dir, codec); ts > max {
			max = ts
		}
	}
	return max
}

func tailFrameTS(dir string, codec segment.SegmentCodec) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var segs []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), codec.FileExt()) {
			segs = append(segs, e.Name())
		}
	}
	if len(segs) == 0 {
		return 0
	}
	sort.Strings(segs)
	f, err := os.Open(filepath.Join(dir, segs[len(segs)-1]))
	if err != nil {
		return 0
	}
	defer f.Close()
	var lastOff int64 = -1
	var lastLen int
	_ = codec.ScanFrames(f, func(off int64, frameLen int) error {
		lastOff, lastLen = off, frameLen
		return nil
	})
	if lastOff < 0 {
		return 0
	}
	payload, _, err := codec.ReadFrame(f, lastOff, lastOff+int64(lastLen))
	if err != nil {
		return 0
	}
	rec, err := decodeRecordFrom(0, payload, verifiesReads(codec))
	if err != nil {
		return 0
	}
	return rec.TS
}

func (x *XWAL) stampTS() int64 {
	x.ensureHydrated()
	if x.cfg.KeepNodeTimes {
		ts := x.lastTS.Load()
		if ts == 0 && x.cfg.probeTS != nil {
			ts = x.cfg.probeTS(x.key)
		}
		return ts
	}
	ts := x.nowMS()
	for {
		cur := x.lastTS.Load()
		if ts <= cur || x.lastTS.CompareAndSwap(cur, ts) {
			return ts
		}
	}
}

func (x *XWAL) LastTS() int64 {
	x.ensureHydrated()
	return x.lastTS.Load()
}

func (x *XWAL) ensureHydrated() {
	if x.hydrated.Load() || !x.hydrated.CompareAndSwap(false, true) {
		return
	}
	if x.cfg.probeTS != nil {
		mergeMax(x.lastTS, x.cfg.probeTS(x.key))
		return
	}
	x.hydrateLastTS()
}

func (x *XWAL) hydrateLastTS() {
	var max int64
	for _, name := range x.channels().order {
		ch := x.channel(name)
		l, err := ch.Log()
		if err != nil {
			continue
		}
		last := l.LastIndex()
		if last == 0 {
			continue
		}
		f, err := l.Read(last)
		if err != nil {
			continue
		}
		r, err := decodeRecordFrom(last, f, ch.verified)
		if err != nil {
			continue
		}
		if r.TS > max {
			max = r.TS
		}
	}
	mergeMax(x.lastTS, max)
}
