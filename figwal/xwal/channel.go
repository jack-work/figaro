package xwal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/jack-work/figaro/figwal/log"
)

type channel struct {
	mu          sync.Mutex
	name        string
	kind        Kind
	rname       string
	dir         string
	openMu      sync.Mutex
	opener      func() (*log.Log, error)
	openErr     error
	lg          *log.Log
	fold        FoldFunc
	initial     []byte
	opaque      bool
	verified    bool
	unkeyed     bool
	fk          map[uint64]uint64
	fkBuilt     bool
	fkNext      uint64
	fkFloor     uint64
	fkScan      bool
	materialize func() error
}

func (ch *channel) Log() (*log.Log, error) {
	ch.openMu.Lock()
	defer ch.openMu.Unlock()
	if ch.openErr != nil {
		return nil, ch.openErr
	}
	if ch.lg != nil && (!ch.lg.Absent() || !pathExists(ch.dir)) {
		return ch.lg, nil
	}
	l, err := ch.opener()
	if err != nil {
		ch.openErr = err
		return nil, err
	}
	ch.lg = l
	return l, nil
}

func (ch *channel) absorbInitial() []byte {
	if ch.kind == ChannelReducible {
		return ch.initial
	}
	return nil
}

func (ch *channel) setLog(l *log.Log) {
	ch.openMu.Lock()
	defer ch.openMu.Unlock()
	ch.lg, ch.openErr = l, nil
}

func (ch *channel) forgetFailedOpen() {
	ch.openMu.Lock()
	defer ch.openMu.Unlock()
	ch.openErr = nil
}

func (ch *channel) opened() *log.Log {
	ch.openMu.Lock()
	defer ch.openMu.Unlock()
	return ch.lg
}

func (ch *channel) lookupAtOrBelow(mainLT uint64) (uint64, bool, error) {
	l, oerr := ch.Log()
	if oerr != nil {
		return 0, false, oerr
	}
	found, ok := uint64(0), false
	err := l.ScanFromEnd(l.LastIndex(), func(idx uint64, payload []byte) error {
		m, derr := decodeMainLT(payload, ch.verified)
		if derr != nil {
			return derr
		}
		if m <= mainLT {
			found, ok = idx, true
			return errStopRange
		}
		return nil
	})
	if err != nil && err != errStopRange {
		return 0, false, err
	}
	return found, ok, nil
}

func (ch *channel) lookup(mainLT uint64) (uint64, bool, error) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if lt, ok := ch.fk[mainLT]; ok {
		return lt, true, nil
	}
	if ch.fkBuilt || (ch.fkScan && mainLT >= ch.fkFloor) {
		return 0, false, nil
	}
	l, oerr := ch.Log()
	if oerr != nil {
		return 0, false, oerr
	}
	if !ch.fkScan {
		ch.fkNext = l.LastIndex()
		ch.fkScan = true
	}
	stopped := false
	err := l.ScanFromEnd(ch.fkNext, func(idx uint64, payload []byte) error {
		m, err := decodeMainLT(payload, ch.verified)
		if err != nil {
			return err
		}
		if _, exists := ch.fk[m]; !exists {
			ch.fk[m] = idx
		}
		ch.fkFloor = m
		if idx > 0 {
			ch.fkNext = idx - 1
		}
		if m <= mainLT {
			stopped = true
			return errStopRange
		}
		return nil
	})
	if err != nil && err != errStopRange {
		return 0, false, err
	}
	if !stopped {
		ch.fkBuilt = true
	}
	lt, ok := ch.fk[mainLT]
	return lt, ok, nil
}

func (x *XWAL) Clear(channelName string) error {
	if err := x.ensurePrivate(); err != nil {
		return err
	}
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	if l := ch.opened(); l != nil {
		if err := l.Close(); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(ch.dir); err != nil {
		return err
	}
	if err := os.MkdirAll(ch.dir, 0o755); err != nil {
		return err
	}
	if ch.kind == ChannelReducible {
		if err := seedWatermark(ch.dir, 1, x.codec, ch.initial); err != nil {
			return err
		}
	} else if err := seedEmptyLog(ch.dir, x.codec); err != nil {
		return err
	}
	l, err := log.Open(ch.dir, x.channelOpts(ch))
	if err != nil {
		return err
	}
	ch.setLog(l)
	ch.fk = map[uint64]uint64{}
	ch.fkBuilt = true
	return nil
}

func (x *XWAL) DiscardFrom(channelName string, channelLT uint64) error {
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	if channelName == x.main {
		return fmt.Errorf("xwal: the main channel is append-only")
	}
	l, err := ch.Log()
	if err != nil {
		return err
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	discardGeneration(ch.dir).Add(1)
	if err := l.DiscardFrom(channelLT); err != nil {
		return err
	}
	ch.fk = map[uint64]uint64{}
	ch.fkBuilt, ch.fkScan, ch.fkNext, ch.fkFloor = false, false, 0, 0
	return nil
}

func (x *XWAL) TruncateFrom(channelName string, channelLT uint64) error {
	if err := x.ensurePrivate(); err != nil {
		return err
	}
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	if channelName == x.main {
		return fmt.Errorf("xwal: the main channel is append-only")
	}
	l, err := ch.Log()
	if err != nil {
		return err
	}
	if l.Absent() {
		return nil
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	discardGeneration(ch.dir).Add(1)
	if err := l.TruncateFrom(channelLT); err != nil {
		return err
	}
	ch.fk = map[uint64]uint64{}
	ch.fkBuilt, ch.fkScan, ch.fkNext, ch.fkFloor = false, false, 0, 0
	return nil
}

func (x *XWAL) TruncateFront(channelName string, beforeLT uint64) error {
	if err := x.ensurePrivate(); err != nil {
		return err
	}
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	if channelName == x.main {
		return fmt.Errorf("xwal: the main channel is append-only")
	}
	l, err := ch.Log()
	if err != nil {
		return err
	}
	if l.Absent() {
		return nil
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if err := l.TruncateFront(beforeLT); err != nil {
		return err
	}
	ch.fk = map[uint64]uint64{}
	ch.fkBuilt, ch.fkScan, ch.fkNext, ch.fkFloor = false, false, 0, 0
	return nil
}

type ChannelInfo struct {
	Name     string
	Kind     Kind
	Reducer  string
	Opaque   bool
	First    uint64
	Last     uint64
	ForkBase uint64
	Err      error
	Segments int
	Absent   bool
}

func (x *XWAL) DurableThrough(name string) uint64 {
	ch := x.channel(name)
	if ch == nil {
		return 0
	}
	l := ch.opened()
	if l == nil {
		return 0
	}
	first, _, pending := l.PendingBounds()
	if !pending {
		return l.LastIndex()
	}
	return first - 1
}

func (x *XWAL) ChannelBounds(name string) (first, last uint64, ok bool) {
	ch := x.channel(name)
	if ch == nil {
		return 0, 0, false
	}
	l, err := ch.Log()
	if err != nil {
		return 0, 0, false
	}
	return l.FirstIndex(), l.LastIndex(), true
}

func (x *XWAL) OpenChannel(name string) error {
	ch := x.channel(name)
	if ch == nil {
		return nil
	}
	ch.forgetFailedOpen()
	_, err := ch.Log()
	return err
}

func (x *XWAL) ChannelForkBase(name string) (uint64, bool) {
	ch := x.channel(name)
	if ch == nil {
		return 0, false
	}
	l, err := ch.Log()
	if err != nil {
		return 0, false
	}
	return l.ForkBase(), true
}

func seamsOf(l *log.Log) []uint64 {
	var seams []uint64
	for d := l.Disk(); d != nil && d.Parent() != nil; d = d.Parent() {
		base := d.ForkBase()
		if base <= 1 {
			break
		}
		if len(seams) == 0 || base < seams[len(seams)-1] {
			seams = append(seams, base)
		}
	}
	return seams
}

func unreadable(broken *fs.PathError) error {
	if broken == nil {
		return nil
	}
	return broken
}

func (x *XWAL) InheritedMeetsOwn(name string) (bool, error) {
	ch := x.channel(name)
	if ch == nil {
		return true, nil
	}
	l, err := ch.Log()
	if err != nil {
		return false, err
	}
	var broken *fs.PathError
	mainLT := func(idx uint64) (uint64, bool) {
		frame, err := l.Read(idx)
		if err != nil {
			errors.As(err, &broken)
			return 0, false
		}
		m, err := decodeMainLT(frame, ch.verified)
		return m, err == nil
	}
	last := l.LastIndex()
	for _, seam := range seamsOf(l) {
		below, ok := mainLT(seam - 1)
		if !ok {
			return false, unreadable(broken)
		}
		if last < seam {
			continue
		}
		if above, ok := mainLT(seam); !ok || below >= above {
			return false, unreadable(broken)
		}
	}
	return true, nil
}

func (x *XWAL) Channels() []ChannelInfo {
	set := x.channels()
	out := make([]ChannelInfo, 0, len(set.order))
	for _, name := range set.order {
		ch := set.byName[name]
		info := ChannelInfo{Name: name, Kind: ch.kind, Reducer: ch.rname, Opaque: ch.opaque}
		l, err := ch.Log()
		if err != nil {
			info.Err = err
			out = append(out, info)
			continue
		}
		info.Absent = l.Absent()
		info.First = l.FirstIndex()
		info.Last = l.LastIndex()
		info.ForkBase = l.ForkBase()
		info.Segments = len(l.SegmentBaseIndexes())
		out = append(out, info)
	}
	return out
}
