package xwal

import (
	"errors"
	"fmt"
)

func (x *XWAL) unkeyedCursors() map[string]uint64 {
	var out map[string]uint64
	for _, name := range x.channels().order {
		ch := x.channel(name)
		if ch == nil || !ch.unkeyed {
			continue
		}
		l, err := ch.Log()
		if err != nil {
			continue
		}
		if out == nil {
			out = make(map[string]uint64, 2)
		}
		out[name] = l.LastIndex()
	}
	return out
}

func (x *XWAL) AppendMain(payload, meta []byte) (uint64, error) {
	lt, _, err := x.AppendMainCursors(payload, meta, nil)
	return lt, err
}

func (x *XWAL) AppendMainCursors(payload, meta []byte, extra map[string]uint64) (uint64, map[string]uint64, error) {
	ch := x.channel(x.main)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	cursors := x.unkeyedCursors()
	if len(extra) > 0 {
		if cursors == nil {
			cursors = make(map[string]uint64, len(extra))
		}
		for k, v := range extra {
			cursors[k] = v
		}
	}
	l, err := ch.Log()
	if err != nil {
		return 0, nil, err
	}
	next := l.LastIndex() + 1
	if err := l.Write(next, encodeStampedFrame(next, payload, meta, ch.opaque, cursors, x.stampTS())); err != nil {
		return 0, nil, err
	}
	if ch.fkScan || ch.fkBuilt {
		ch.fk[next] = next
	}
	return next, cursors, nil
}

var ErrNotNew = errors.New("xwal: the channel already holds a record at or after that main LT")

func (x *XWAL) Append(channelName string, mainLT uint64, payload, meta []byte) (uint64, error) {
	return x.appendKeyed(channelName, mainLT, payload, meta, false)
}

func (x *XWAL) AppendNew(channelName string, mainLT uint64, payload, meta []byte) (uint64, error) {
	return x.appendKeyed(channelName, mainLT, payload, meta, true)
}

func (x *XWAL) appendKeyed(channelName string, mainLT uint64, payload, meta []byte, strict bool) (uint64, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return 0, fmt.Errorf("%w %q", ErrNoChannel, channelName)
	}
	if channelName == x.main {
		return 0, fmt.Errorf("xwal: use AppendMain for the main channel")
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	l, oerr := ch.writable()
	if oerr != nil {
		return 0, oerr
	}
	if ch.unkeyed {
		next := l.LastIndex() + 1
		if err := l.Write(next, encodeChannelFrame(0, payload, meta, ch.opaque, x.stampTS())); err != nil {
			return 0, err
		}
		return next, nil
	}
	if lastMain, ok, err := x.tailMain(ch); err != nil {
		return 0, err
	} else if strict && ok && mainLT <= lastMain {
		return 0, fmt.Errorf("%w: channel %q got %d, last %d", ErrNotNew, channelName, mainLT, lastMain)
	} else if ok && mainLT < lastMain {
		return 0, fmt.Errorf("xwal: channel %q main-LT must be non-decreasing: got %d, last %d",
			channelName, mainLT, lastMain)
	}
	next := l.LastIndex() + 1
	if err := l.Write(next, encodeChannelFrame(mainLT, payload, meta, ch.opaque, x.stampTS())); err != nil {
		return 0, err
	}
	if ch.fkScan || ch.fkBuilt {
		ch.fk[mainLT] = next
	}
	return next, nil
}

func (x *XWAL) syncAll() error {
	if ch := x.channel(x.main); ch != nil {
		if l := ch.opened(); l != nil {
			if err := l.Sync(); err != nil {
				return err
			}
		}
	}
	for _, name := range x.channels().order {
		if name == x.main {
			continue
		}
		l := x.channel(name).opened()
		if l == nil {
			continue
		}
		if err := l.Sync(); err != nil {
			return err
		}
	}
	return nil
}

func (x *XWAL) SyncCoherent() error { return x.syncCoherent() }

func (x *XWAL) syncCoherent() error {
	main := x.channel(x.main)
	if main == nil {
		return x.syncAll()
	}
	mainLog := main.opened()
	if mainLog == nil {
		return nil
	}
	if err := mainLog.Sync(); err != nil {
		return fmt.Errorf("channel %s: %w", x.main, err)
	}
	mainTail := mainLog.Disk().LastIndex()
	for _, name := range x.channels().order {
		if name == x.main {
			continue
		}
		ch := x.channel(name)
		if ch.opened() == nil {
			continue
		}
		target, err := coherentTarget(ch, mainTail)
		if err != nil {
			return err
		}
		if err := ch.opened().SyncThrough(target); err != nil {
			return fmt.Errorf("channel %s: %w", name, err)
		}
	}
	return nil
}

func coherentTarget(ch *channel, mainTail uint64) (uint64, error) {
	first, last, ok := ch.opened().PendingBounds()
	if !ok {
		return 0, nil
	}
	limit := mainTail
	if ch.kind == ChannelReducible {
		limit++
	}
	for idx := last; idx >= first; idx-- {
		f, err := ch.opened().Read(idx)
		if err != nil {
			return 0, err
		}
		m, err := decodeMainLT(f, ch.verified)
		if err != nil {
			return 0, err
		}
		if m <= limit {
			return idx, nil
		}
		if idx == first {
			break
		}
	}
	return 0, nil
}

func (x *XWAL) WriteChannelThrough(channelName string, idx uint64) error {
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return err
	}
	return l.WriteThrough(idx)
}

func (x *XWAL) SyncChannelThrough(channelName string, idx uint64) error {
	ch := x.channel(channelName)
	if ch == nil {
		return fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return err
	}
	return l.SyncThrough(idx)
}
