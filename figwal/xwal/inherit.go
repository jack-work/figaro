package xwal

import (
	"fmt"
	"slices"
)

type InheritReport struct {
	Converted int
	Saved     int64
}

func (t *Trunks) InheritForkWatermarks(channel string, damaged func(node string, err error) error) (InheritReport, error) {
	var r InheritReport
	keys, err := t.parentsFirstTracked()
	if err != nil {
		return r, err
	}
	for _, key := range keys {
		t.cfg.stepped()
		saved, done, err := t.inheritForkWatermarkCut(key, channel)
		if err != nil {
			if err := damaged(key, fmt.Errorf("xwal: inherit %q channel %q: %w", key, channel, err)); err != nil {
				return r, err
			}
			continue
		}
		if done {
			r.Converted++
			r.Saved += saved
		}
	}
	return r, nil
}

func (t *Trunks) parentsFirstTracked() ([]string, error) {
	end, err := t.beginTrackedRead()
	if err != nil {
		return nil, err
	}
	defer end()
	return t.parentsFirst(), nil
}

func (t *Trunks) inheritForkWatermarkCut(key, channel string) (int64, bool, error) {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	end, err := t.beginTrackedRead()
	if err != nil {
		return 0, false, err
	}
	defer end()
	return t.inheritForkWatermark(key, channel)
}

func (t *Trunks) inheritForkWatermark(key, channel string) (int64, bool, error) {
	x, err := t.openHotTopology(key)
	if err != nil {
		return 0, false, err
	}
	defer x.Close()
	ch := x.channel(channel)
	if ch == nil || ch.kind != ChannelReducible {
		return 0, false, nil
	}
	l, err := ch.Log()
	if err != nil {
		return 0, false, err
	}
	if l.Absent() || l.ForkBase() <= 1 {
		return 0, false, nil
	}
	defer t.beginSegmentCut(key)()
	before := l.Disk().InheritingSegment()
	saved, err := l.InheritOwnWatermark(statesEqual)
	if err != nil {
		return 0, false, err
	}
	return saved, before == 0 && l.Disk().InheritingSegment() > 0, nil
}

func (t *Trunks) parentsFirst() []string {
	all := t.idx.All()
	depth := map[string]int{}
	var depthOf func(string, int) int
	depthOf = func(key string, guard int) int {
		if d, ok := depth[key]; ok {
			return d
		}
		n := all[key]
		d := 0
		if n != nil && n.From != "" && guard < len(all) {
			d = depthOf(n.From, guard+1) + 1
		}
		depth[key] = d
		return d
	}
	keys := make([]string, 0, len(all))
	for key := range all {
		depthOf(key, 0)
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if depth[a] != depth[b] {
			return depth[a] - depth[b]
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	return keys
}
