package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/figwal/log"
)

const asideName = ".aside"

var ErrChannelMoved = errors.New("xwal: the channel was written or forked since it was read")

func (t *Trunks) UnsharedRows(trunk, channel string) (from, last uint64, err error) {
	node, err := t.trackedHeadKey(trunk)
	if err != nil {
		return 0, 0, err
	}
	x, err := t.Head(trunk)
	if err != nil {
		return 0, 0, err
	}
	defer x.Close()
	ch := x.channel(channel)
	if ch == nil {
		return 0, 0, fmt.Errorf("xwal: no channel %q", channel)
	}
	l, err := ch.Log()
	if err != nil {
		return 0, 0, err
	}
	from, err = t.firstUnshared(node, channel, l)
	return from, l.LastIndex(), err
}

func (t *Trunks) trackedHeadKey(trunk string) (string, error) {
	end, err := t.beginTrackedRead()
	if err != nil {
		return "", err
	}
	defer end()
	return t.headKey(trunk)
}

func (t *Trunks) firstUnshared(node, channel string, l *log.Log) (uint64, error) {
	births, reading := t.birthPinsOn(node, channel)
	if reading {
		return 0, ErrChannelMoved
	}
	pins, err := t.pinsOn(node, channel)
	if err != nil {
		return 0, err
	}
	from := max(l.ForkBase(), 1)
	for _, pin := range append(pins, births...) {
		from = max(from, pin+1)
	}
	return from, nil
}

func (t *Trunks) CutToAside(trunk, channel string, from, last uint64, aside []byte) error {
	return t.cutChannel(trunk, channel, func(x *XWAL) error {
		node := x.branch[0]
		defer t.beginSegmentCut(node)()
		ch := x.channel(channel)
		if ch == nil {
			return fmt.Errorf("xwal: no channel %q", channel)
		}
		l, err := ch.Log()
		if err != nil {
			return err
		}
		unshared, err := t.firstUnshared(node, channel, l)
		if err != nil {
			return err
		}
		if l.Absent() || from < unshared || l.LastIndex() != last {
			return ErrChannelMoved
		}
		path := filepath.Join(ch.dir, asideName)
		if len(aside) > 0 {
			err = writeSyncedFile(path, aside)
		} else if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err != nil {
			return err
		}
		return x.TruncateFrom(channel, from)
	})
}

func (t *Trunks) DropAside(trunk, channel string) error {
	return t.cutChannel(trunk, channel, func(x *XWAL) error {
		node := x.branch[0]
		defer t.beginSegmentCut(node)()
		births, reading := t.birthPinsOn(node, channel)
		if reading || len(births) > 0 || len(t.idx.ChildrenOf(node)) > 0 {
			return ErrChannelMoved
		}
		ch := x.channel(channel)
		if ch == nil {
			return fmt.Errorf("xwal: no channel %q", channel)
		}
		if err := os.Remove(filepath.Join(ch.dir, asideName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

type Aside struct {
	Trunk string
	Body  []byte
}

func (t *Trunks) Asides(trunk, channel string) ([]Aside, error) {
	var out []Aside
	refs := t.Ancestry(trunk)
	for i := len(refs) - 1; i >= 0; i-- {
		id := refs[i].Node
		node, err := t.trackedHeadKey(id)
		if errors.Is(err, ErrUnknownTrunk) {
			continue
		}
		if err != nil {
			return nil, err
		}
		body, err := os.ReadFile(filepath.Join(t.root, filepath.FromSlash(channel), fsName(node), asideName))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, Aside{Trunk: id, Body: body})
	}
	return out, nil
}

type RowFiles struct {
	Trunk     string
	Channel   string
	Bytes     int64
	Aside     int64
	Forked    bool
	WrittenAt time.Time
}

func (t *Trunks) RowFilesOf(channels []string) ([]RowFiles, error) {
	end, err := t.beginTrackedRead()
	if err != nil {
		return nil, err
	}
	nodes := t.idx.All()
	heads, forked := map[string]string{}, map[string]bool{}
	for key, n := range nodes {
		forked[n.From] = true
		if head, ok := t.idx.Head(n.Trunk); ok && head == key {
			heads[key] = n.Trunk
		}
	}
	end()
	var out []RowFiles
	for _, channel := range channels {
		dirs, err := os.ReadDir(filepath.Join(t.root, filepath.FromSlash(channel)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			key := keyName(dir.Name())
			trunk, ok := heads[key]
			if !ok || !dir.IsDir() {
				continue
			}
			own, err := filesIn(filepath.Join(t.root, filepath.FromSlash(channel), dir.Name()))
			if err != nil {
				return nil, err
			}
			if own.segments == 0 && own.aside == 0 {
				continue
			}
			main, err := filesIn(t.irDir(key))
			if err != nil {
				return nil, err
			}
			out = append(out, RowFiles{Trunk: trunk, Channel: channel, Bytes: own.segments, Aside: own.aside, Forked: forked[key], WrittenAt: main.newest})
		}
	}
	return out, nil
}

type nodeFiles struct {
	segments int64
	aside    int64
	newest   time.Time
}

func filesIn(dir string) (f nodeFiles, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	for _, e := range entries {
		if e.Name() != asideName && !disk.IsSegmentFile(e.Name()) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return f, err
		}
		if e.Name() == asideName {
			f.aside = info.Size()
			continue
		}
		f.segments += info.Size()
		if info.ModTime().After(f.newest) {
			f.newest = info.ModTime()
		}
	}
	if !f.newest.IsZero() {
		return f, nil
	}
	info, err := os.Stat(dir)
	if err == nil {
		f.newest = info.ModTime()
	}
	return f, nil
}
