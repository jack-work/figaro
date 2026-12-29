package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jack-work/figaro/figwal/disk"
)

type MergeOptions struct {
	Below  uint64
	Pins   []uint64
	DryRun bool
	Before func() error
	GoOn   func() error
}

type MergeReport struct {
	Node     string
	Channel  string
	Pins     []uint64
	Segments int
	Versions uint64
	Saved    int64
}

var errMergeHasMeta = errors.New("xwal: a record with meta or cursors cannot be merged")

func (t *Trunks) MergeSealed(node, channel string, opt MergeOptions) (MergeReport, error) {
	r := MergeReport{Node: node, Channel: channel}
	x, err := t.openTracked(node)
	if err != nil {
		return r, err
	}
	defer x.Close()
	ch := x.channel(channel)
	if ch == nil {
		return r, fmt.Errorf("xwal: no channel %q", channel)
	}
	if ch.merge == nil {
		return r, fmt.Errorf("xwal: channel %q has no way to merge its patches", channel)
	}
	l, err := ch.Log()
	if err != nil {
		return r, err
	}
	d := l.Disk()
	if !opt.DryRun {
		if err := d.SweepMergeLeftovers(); err != nil {
			return r, err
		}
	}
	pins, busy, err := t.forkPinsNow(node, channel)
	if err != nil || busy {
		return r, err
	}
	if at, ok := d.InheritedPin(); ok {
		pins = append(pins, at)
	}
	r.Pins = slices.Concat(pins, opt.Pins)
	slices.Sort(r.Pins)
	r.Pins = slices.Compact(r.Pins)
	started := false
	err = d.MergeAll(disk.MergePins{Versions: r.Pins, From: opt.Below}, ch.mergerWhile(opt.GoOn), func(plan *disk.MergePlan) (bool, error) {
		if !opt.DryRun {
			if !started && opt.Before != nil {
				if err := opt.Before(); err != nil {
					return false, err
				}
			}
			started = true
			if err := d.WriteMerge(plan); err != nil {
				return false, err
			}
			if swapped, err := t.swapMerge(node, channel, d, plan); err != nil || !swapped {
				return false, err
			}
		}
		r.Segments += plan.Segments
		r.Versions += plan.Versions
		r.Saved += plan.Before - plan.After
		return true, nil
	})
	if err != nil {
		err = fmt.Errorf("xwal: merge %q channel %q: %w", node, channel, err)
	}
	return r, err
}

func (t *Trunks) openTracked(node string) (*XWAL, error) {
	end, err := t.beginTrackedRead()
	if err != nil {
		return nil, err
	}
	defer end()
	if t.node(node) == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownTrunk, node)
	}
	return t.openHotTopology(node)
}

func (t *Trunks) forkPinsNow(node, channel string) ([]uint64, bool, error) {
	end, err := t.beginTrackedRead()
	if err != nil {
		return nil, false, err
	}
	defer end()
	return t.forkPins(node, channel)
}

func (t *Trunks) forkPins(node, channel string) (pins []uint64, busy bool, err error) {
	births, reading := t.birthPinsOn(node, channel)
	if reading {
		return nil, true, nil
	}
	if pins, err = t.pinsOn(node, channel); err != nil {
		return nil, false, err
	}
	for _, child := range t.idx.ChildrenOf(node) {
		if halfAbsorbed(filepath.Join(t.root, channel, fsName(child))) {
			return nil, true, nil
		}
	}
	return append(pins, births...), false, nil
}

func halfAbsorbed(dir string) bool {
	base, err := disk.ForkBaseOf(dir)
	if err != nil || base <= 1 {
		return err != nil
	}
	first, err := disk.FirstSegmentBase(dir)
	return err != nil || first > 0 && first < base
}

func (t *Trunks) swapMerge(node, channel string, d *disk.Log, plan *disk.MergePlan) (bool, error) {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	end, err := t.beginTrackedRead()
	if err != nil {
		return false, errors.Join(err, d.DropMerge(plan))
	}
	defer end()
	if t.node(node) == nil {
		return false, dropGone(d, plan)
	}
	defer t.beginSegmentCut(node)()
	t.cutStep()
	pins, busy, err := t.forkPins(node, channel)
	if err != nil || busy || slices.ContainsFunc(pins, plan.Holds) {
		return false, errors.Join(err, d.DropMerge(plan))
	}
	return d.SwapMerge(plan)
}

func dropGone(d *disk.Log, plan *disk.MergePlan) error {
	if err := d.DropMerge(plan); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

type frameMerger struct {
	patches PatchMerger
	last    Record
	goOn    func() error
}

func (ch *channel) mergerWhile(goOn func() error) disk.Merger {
	if goOn == nil {
		goOn = func() error { return nil }
	}
	return func(state []byte) (disk.Merging, error) {
		if len(state) == 0 {
			state = ch.initial
		}
		patches, err := ch.merge(state)
		return &frameMerger{patches: patches, goOn: goOn}, err
	}
}

func (m *frameMerger) Pass(frame []byte) error {
	_, patch, err := decodeFrame(frame)
	if err != nil {
		return err
	}
	return m.patches.Pass(patch)
}

func (m *frameMerger) Add(frame []byte) error {
	if err := m.goOn(); err != nil {
		return err
	}
	rec, err := decodeRecordFrom(0, frame, true)
	if err != nil {
		return err
	}
	if len(rec.Meta) > 0 || len(rec.Cursors) > 0 {
		return errMergeHasMeta
	}
	m.last = rec
	return m.patches.Add(rec.Payload)
}

func (m *frameMerger) Net() ([]byte, error) {
	patch, err := m.patches.Net()
	if err != nil {
		return nil, err
	}
	return encodeChannelFrame(m.last.MainLT, patch, nil, false, m.last.TS), nil
}
