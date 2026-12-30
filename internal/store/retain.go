package store

import (
	"github.com/jack-work/figaro/api/form"

	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync/atomic"
	"time"
)

type FormRetention struct {
	ID      string
	Pins    int
	Dropped int
	Bytes   int64
}

func (b *XwalBackend) RetainForms(ctx context.Context, dryRun bool, pace time.Duration) ([]FormRetention, error) {
	out, _, err := b.RetainFormsCounted(ctx, dryRun, pace)
	return out, err
}

func (b *XwalBackend) RetainFormsCounted(ctx context.Context, dryRun bool, pace time.Duration) ([]FormRetention, int, error) {
	if audit := b.ReconcileStudyIndex(); audit.Added > 0 || audit.Removed > 0 || audit.Rebuilt > 0 {
		slog.Info("study index reconciled", "sources", audit.Sources, "added", audit.Added, "removed", audit.Removed, "rebuilt", audit.Rebuilt)
	}
	t := b.store.trunks
	if err := t.EveryMarkerRead(); err != nil {
		return nil, 0, err
	}
	nodes := t.Nodes()
	keys := make([]string, 0, len(nodes))
	for key, n := range nodes {
		if n.Kind == "form" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []FormRetention
	var errs error
	scanned := 0
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return out, scanned, err
		}
		scanned++
		id := nodes[key].Trunk
		if ok, err := t.MayRetain(key, chanForm); err != nil {
			errs = errors.Join(errs, fmt.Errorf("form %s: %w", id, err))
			continue
		} else if !ok {
			continue
		}
		floor, skip := b.retentionFloor(key)
		if skip || b.inDoubt(id) {
			continue
		}
		r, err := t.RetainBelow(key, chanForm, floor, dryRun)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("form %s: %w", id, err))
		}
		if len(r.Dropped) > 0 {
			out = append(out, FormRetention{ID: id, Pins: len(r.Pins), Dropped: len(r.Dropped), Bytes: r.Bytes()})
		}
		if pace > 0 && !dryRun {
			select {
			case <-ctx.Done():
				return out, scanned, ctx.Err()
			case <-time.After(pace):
			}
		}
	}
	return out, scanned, errs
}

func (b *XwalBackend) retentionFloor(key string) (floor uint64, skip bool) {
	snap, ok := b.headState(key)
	if !ok {
		return 0, true
	}
	floor, skip = b.policyFloor(key, snap)
	if skip {
		return 0, true
	}
	if keep := HistoryKeepOf(snap); keep > 0 && !form.RuntimeHas(snap, TombstoneKey) {
		kept, ok := b.firstRecordSince(key, retentionClock().Add(-keep))
		if !ok {
			return 0, true
		}
		floor = min(floor, kept)
	}
	ix, err := b.keptStudyIndexOf(b.trunkOf(key))
	if err != nil {
		return 0, true
	}
	if need, studied := ix.Floor(); studied && need < floor {
		floor = need
	}
	return floor, floor == 0
}

func (b *XwalBackend) policyFloor(key string, snap form.Snapshot) (uint64, bool) {
	hist, err := form.ParseHistory(HistoryOf(snap))
	if err != nil || hist.Full {
		return 0, true
	}
	if form.RuntimeHas(snap, TombstoneKey) {
		hist = form.History{Studied: true}
	}
	if !hist.Studied && hist.Last == 0 {
		mode := RetentionModeOf(snap)
		if mode == "" && hist.Short {
			mode = RetentionMarks
		}
		if mode == "" {
			mode = *retentionDefault.Load()
		}
		switch mode {
		case RetentionNone:
			return 0, true
		case RetentionMarks:
			low := LowestMark(MarksOf(snap))
			return low, low == 0
		}
	}
	head, ok := b.store.formTail(b.trunkOf(key))
	if !ok || head <= hist.Last {
		return 0, true
	}
	return head - hist.Last, false
}

func (b *XwalBackend) trunkOf(key string) string {
	if n, ok := b.store.trunks.Nodes()[key]; ok && n.Trunk != "" {
		return n.Trunk
	}
	return key
}

var retentionClock = time.Now

func (b *XwalBackend) firstRecordSince(key string, cutoff time.Time) (uint64, bool) {
	id := key
	if n, ok := b.store.trunks.Nodes()[key]; ok && n.Trunk != "" {
		id = n.Trunk
	}
	xw, err := b.store.openNode(id)
	if err != nil {
		return 0, false
	}
	defer xw.Close()
	first, last, err := xw.ChannelBounds(chanForm)
	if err != nil {
		return 0, false
	}
	first = max(first, xw.ChannelFloor(chanForm)+1, 1)
	ms := cutoff.UnixMilli()
	lo, hi := first, last+1
	for lo < hi {
		mid := lo + (hi-lo)/2
		rec, err := xw.RunAt(chanForm, mid)
		if err != nil {
			return 0, false
		}
		if rec.TS != 0 && rec.TS >= ms {
			hi = min(mid, rec.First)
		} else {
			lo = rec.ChannelLT + 1
		}
	}
	return lo, true
}

func (b *XwalBackend) headState(key string) (form.Snapshot, bool) {
	id := b.trunkOf(key)
	b.mu.Lock()
	f := b.forms[id]
	b.mu.Unlock()
	if f != nil {
		snap, _ := f.Snapshot()
		return snap, true
	}
	xw, err := b.store.openNode(id)
	if err != nil {
		return form.Snapshot{}, false
	}
	defer xw.Close()
	_, last, err := xw.ChannelBounds(chanForm)
	if err != nil {
		return form.Snapshot{}, false
	}
	if last == 0 {
		return form.Snapshot{}, true
	}
	raw, err := xw.StateAt(chanForm, last)
	if err != nil {
		return form.Snapshot{}, false
	}
	snap, _, err := decodeFormWatermark(raw)
	return snap, err == nil
}

var retentionDefault atomic.Pointer[string]

func init() { SetRetentionDefault("") }

func SetRetentionDefault(mode string) { retentionDefault.Store(&mode) }
