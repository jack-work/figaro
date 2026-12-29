package store

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
)

const (
	ReapedKey      = form.ReapedKey
	ReapedUntilKey = form.ReapedUntilKey
	ReapedByKey    = form.ReapedByKey
)

type ReapedEntry struct {
	ID      string
	Root    string
	AtMS    int64
	UntilMS int64
	By      string
}

func reapedEntryOf(id string, meta *AriaMeta) (ReapedEntry, bool) {
	if meta == nil || meta.ReapedAtMS == 0 || meta.ReapedRoot == "" {
		return ReapedEntry{}, false
	}
	return ReapedEntry{ID: id, Root: meta.ReapedRoot, AtMS: meta.ReapedAtMS, UntilMS: meta.ReapedUntilMS, By: meta.ReapedBy}, true
}

func ReapedUntilValue(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseReapedUntil(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UnixMilli(), nil
	}
	return strconv.ParseInt(raw, 10, 64)
}

func (b *XwalBackend) reapedNotedLocked(id string, meta *AriaMeta) bool {
	if b.reaped == nil {
		return false
	}
	e, ok := reapedEntryOf(id, meta)
	prev, had := b.reaped[id]
	switch {
	case ok && (!had || prev != e):
		b.holdReapedLocked(e)
		return true
	case !ok && had:
		b.dropReapedLocked(id)
		return true
	}
	return false
}

func (b *XwalBackend) holdReapedLocked(e ReapedEntry) {
	b.dropReapedLocked(e.ID)
	b.reaped[e.ID] = e
	group := b.reapedUnder[e.Root]
	if group == nil {
		group = map[string]bool{}
		b.reapedUnder[e.Root] = group
	}
	group[e.ID] = true
}

func (b *XwalBackend) dropReapedLocked(id string) {
	e, held := b.reaped[id]
	if !held {
		return
	}
	delete(b.reaped, id)
	group := b.reapedUnder[e.Root]
	delete(group, id)
	if len(group) == 0 {
		delete(b.reapedUnder, e.Root)
	}
}

func (b *XwalBackend) seedReapedLocked(found map[string]ReapedEntry) {
	b.reaped = make(map[string]ReapedEntry, len(found))
	b.reapedUnder = map[string]map[string]bool{}
	for _, e := range found {
		b.holdReapedLocked(e)
	}
}

func (b *XwalBackend) ReapedUnder(root string) []ReapedEntry {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	out := make([]ReapedEntry, 0, len(b.reapedUnder[root]))
	for id := range b.reapedUnder[root] {
		out = append(out, b.reaped[id])
	}
	b.ttlMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (b *XwalBackend) Reaped() []ReapedEntry {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	out := make([]ReapedEntry, 0, len(b.reaped))
	for _, e := range b.reaped {
		out = append(out, e)
	}
	b.ttlMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Root != out[j].Root {
			return out[i].Root < out[j].Root
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (b *XwalBackend) ReapedForget(ids ...string) {
	b.ttlMu.Lock()
	changed := false
	for _, id := range ids {
		if _, ok := b.reaped[id]; ok {
			b.dropReapedLocked(id)
			changed = true
		}
	}
	b.ttlMu.Unlock()
	if changed {
		b.reapedChanged()
	}
}

func (b *XwalBackend) OnReapedChange(fn func()) {
	b.ttlMu.Lock()
	b.onReaped = append(b.onReaped, fn)
	b.ttlMu.Unlock()
}

func (b *XwalBackend) reapedChanged() {
	b.ttlMu.Lock()
	fns := append([]func(){}, b.onReaped...)
	b.ttlMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}
