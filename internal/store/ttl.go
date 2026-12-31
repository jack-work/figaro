package store

// The deadline lives in the _meta sidecar, never on the bound form: the sweep must
// find what is due without opening nodes.

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/hierarchy"
)

const SystemTTLKey = "system.ttl"

const SystemKeepaliveKey = "system.keepalive"

const SystemTTLMaxKey = "system.ttl_max"

const (
	SystemRetiredKey = form.RetireRequestKey
	RetiredKey       = form.RetiredKey
)

const SystemReapIfEmptyKey = "system.reap_if_empty"

const ReapIfEmptyGrace = time.Minute

type TTLEntry struct {
	ID           string
	TTL          time.Duration
	CreatedAtMS  int64
	DeadlineMS   int64
	LatestMS     int64
	Keepalive    *time.Duration
	RetiredAtMS  int64
	LastAccessMS int64
	ReapedAtMS   int64
	ReapIfEmpty  bool
}

func (e TTLEntry) Expired(nowMS int64) bool { return e.TTL > 0 && e.DeadlineMS <= nowMS }

func (e TTLEntry) PlacedUntil() int64 {
	if e.Keepalive != nil && e.TTL <= *e.Keepalive {
		return hierarchy.EndsByDisuse(e.DeadlineMS)
	}
	return e.DeadlineMS
}

func (e TTLEntry) Due(nowMS int64) bool {
	return e.Expired(nowMS) || (e.ReapIfEmpty && e.CreatedAtMS+ReapIfEmptyGrace.Milliseconds() <= nowMS)
}

func (e TTLEntry) EmptyReapsAt(lastWriteMS int64) int64 {
	return max(e.CreatedAtMS, LastUse(e.LastAccessMS, lastWriteMS)) + ReapIfEmptyGrace.Milliseconds()
}

func (e TTLEntry) KeepaliveOr(def time.Duration) time.Duration {
	if e.Keepalive != nil {
		return max(*e.Keepalive, 0)
	}
	if e.RetiredAtMS > 0 {
		return 0
	}
	return max(def, 0)
}

func KeepaliveFor(meta *AriaMeta, def time.Duration) time.Duration {
	if meta == nil {
		return max(def, 0)
	}
	e := TTLEntry{RetiredAtMS: meta.RetiredAtMS}
	if meta.KeepaliveMS != nil {
		ka := time.Duration(*meta.KeepaliveMS) * time.Millisecond
		e.Keepalive = &ka
	}
	return e.KeepaliveOr(def)
}

func (e TTLEntry) ReapsAt(def time.Duration, lastWriteMS int64) int64 {
	at := max(e.DeadlineMS, LastUse(e.LastAccessMS, lastWriteMS)+e.KeepaliveOr(def).Milliseconds())
	if e.LatestMS > 0 {
		return min(at, e.LatestMS)
	}
	return at
}

func (m *AriaMeta) latestMS() int64 {
	if m == nil || m.TTLMaxMS <= 0 {
		return 0
	}
	return m.CreatedAtMS + m.TTLMaxMS
}

func (m *AriaMeta) PastItsLatest(nowMS int64) bool {
	latest := m.latestMS()
	return latest > 0 && latest <= nowMS
}

func KeptAlive(meta *AriaMeta, def time.Duration, lastUseMS, nowMS int64) bool {
	ka := KeepaliveFor(meta, def)
	return ka > 0 && lastUseMS+ka.Milliseconds() > nowMS && !meta.PastItsLatest(nowMS)
}

func LastUse(accessMS, lastWriteMS int64) int64 {
	if accessMS > 0 {
		return accessMS
	}
	return lastWriteMS
}

func ParseTTL(s string) (time.Duration, error) { return form.ParseLifetime(s) }

// ttlOf: spoke reports whether the patch names the key at all; a removal clears the lifetime.
func ttlOf(patch message.Patch) (raw string, spoke bool) {
	return stringKeyOf(patch, SystemTTLKey)
}

func stringKeyOf(patch message.Patch, key string) (raw string, spoke bool) {
	e, ok := patch.Entry(key)
	if !ok {
		return "", false
	}
	if e.IsRemoval() {
		return "", true
	}
	return lifetimeString(e.New), true
}

func lifetimeString(raw json.RawMessage) string { return form.ScalarString(raw) }

type lifetimeChange struct {
	ttl          *time.Duration
	ttlMax       *time.Duration
	keepalive    *time.Duration
	keepaliveSet bool
	retired      *string
	reapIfEmpty  *bool
	reapedRoot   *string
	reapedUntil  *int64
	reapedBy     *string
	quotaSpoke   bool
	aliasSpoke   bool
	quota        *int
	ownerMade    *bool
	successionOf *string
	kind         *string
}

func lifetimeOf(id string, patch message.Patch) (lifetimeChange, bool) {
	return lifetimeFrom(id, func(key string) (string, bool) { return stringKeyOf(patch, key) })
}

func lifetimeOfForm(id string, snap form.Snapshot) lifetimeChange {
	c, _ := lifetimeFrom(id, func(key string) (string, bool) {
		raw, ok := snap.Get(key)
		if !ok {
			return "", true
		}
		return lifetimeString(raw), true
	})
	return c
}

func lifetimeFrom(id string, valueOf func(key string) (string, bool)) (lifetimeChange, bool) {
	var c lifetimeChange
	if raw, spoke := valueOf(SystemTTLKey); spoke {
		if ttl, err := ParseTTL(raw); err != nil {
			slog.Warn("system.ttl ignored", "node", id, "value", raw, "err", err)
		} else {
			c.ttl = &ttl
		}
	}
	if raw, spoke := valueOf(SystemTTLMaxKey); spoke {
		if latest, err := ParseTTL(raw); err != nil {
			slog.Warn("system.ttl_max ignored", "node", id, "value", raw, "err", err)
		} else {
			c.ttlMax = &latest
		}
	}
	if raw, spoke := valueOf(SystemKeepaliveKey); spoke {
		if ka, err := ParseTTL(raw); err != nil {
			slog.Warn("system.keepalive ignored", "node", id, "value", raw, "err", err)
		} else {
			c.keepalive, c.keepaliveSet = &ka, strings.TrimSpace(raw) != ""
		}
	}
	if raw, spoke := runtimeFrom(valueOf, RetiredKey); spoke {
		reason := RetiredReason(raw)
		c.retired = &reason
	}
	if raw, spoke := valueOf(SystemReapIfEmptyKey); spoke {
		on := retiredValue(raw)
		c.reapIfEmpty = &on
	}
	if raw, spoke := runtimeFrom(valueOf, ReapedKey); spoke {
		root := strings.TrimSpace(raw)
		c.reapedRoot = &root
	}
	if raw, spoke := runtimeFrom(valueOf, ReapedUntilKey); spoke {
		if ms, err := parseReapedUntil(raw); err != nil {
			slog.Warn("runtime.reaped_until ignored", "node", id, "value", raw, "err", err)
		} else {
			c.reapedUntil = &ms
		}
	}
	if raw, spoke := runtimeFrom(valueOf, ReapedByKey); spoke {
		by := strings.TrimSpace(raw)
		c.reapedBy = &by
	}
	if raw, spoke := valueOf(form.OwnerMadeKey); spoke {
		made := form.Truthy(raw)
		c.ownerMade = &made
	}
	if raw, spoke := valueOf(form.SuccessionOfKey); spoke {
		of := strings.TrimSpace(raw)
		c.successionOf = &of
	}
	if _, spoke := valueOf(form.LifecycleStatusKey); spoke {
		c.aliasSpoke = true
	}
	if raw, spoke := valueOf(form.FanoutQuotaKey); spoke {
		c.quotaSpoke = true
		if raw != "" {
			if n, err := strconv.Atoi(raw); err != nil || n < 0 {
				slog.Warn("system.fanout.quota ignored", "node", id, "value", raw)
			} else {
				c.quota = &n
			}
		}
	}
	if raw, spoke := valueOf(form.KindKey); spoke {
		kind := strings.TrimSpace(raw)
		c.kind = &kind
	}
	return c, c.ttl != nil || c.ttlMax != nil || c.keepalive != nil || c.retired != nil || c.reapIfEmpty != nil || c.reapedRoot != nil || c.reapedUntil != nil || c.reapedBy != nil || c.quotaSpoke || c.aliasSpoke || c.ownerMade != nil || c.successionOf != nil || c.kind != nil
}

func retiredValue(raw string) bool { return form.Truthy(raw) }

func (c lifetimeChange) applyTo(m *AriaMeta, now int64) {
	if c.ttl != nil {
		m.TTLMS = c.ttl.Milliseconds()
	}
	if c.ttlMax != nil {
		m.TTLMaxMS = c.ttlMax.Milliseconds()
	}
	if c.keepalive != nil {
		if c.keepaliveSet {
			ms := c.keepalive.Milliseconds()
			m.KeepaliveMS = &ms
		} else {
			m.KeepaliveMS = nil
		}
	}
	if c.retired != nil {
		switch {
		case *c.retired == "":
			m.RetiredAtMS, m.RetiredReason = 0, ""
		case m.RetiredAtMS == 0:
			m.RetiredAtMS, m.RetiredReason = now, *c.retired
		default:
			m.RetiredReason = *c.retired
		}
	}
	if c.reapIfEmpty != nil {
		m.ReapIfEmpty = *c.reapIfEmpty
	}
	if c.reapedRoot != nil {
		switch {
		case *c.reapedRoot == "":
			m.ReapedAtMS, m.ReapedRoot = 0, ""
		case m.ReapedAtMS == 0 || m.ReapedRoot != *c.reapedRoot:
			m.ReapedAtMS, m.ReapedRoot = now, *c.reapedRoot
		}
	}
	if c.reapedUntil != nil {
		m.ReapedUntilMS = *c.reapedUntil
	}
	if c.reapedBy != nil {
		m.ReapedBy = *c.reapedBy
	}
	if m.ReapedAtMS == 0 {
		m.ReapedUntilMS, m.ReapedBy = 0, ""
	}
	if c.quotaSpoke {
		m.FanoutQuota = c.quota
	}
	if c.ownerMade != nil {
		m.OwnerMade = *c.ownerMade
	}
	if c.successionOf != nil {
		m.SuccessionOf = *c.successionOf
	}
	if c.kind != nil {
		m.Kind = *c.kind
	}
}

func sameLifetime(a, b *AriaMeta) bool {
	ka, kb := a.KeepaliveMS, b.KeepaliveMS
	return a.TTLMS == b.TTLMS && a.TTLMaxMS == b.TTLMaxMS && a.RetiredAtMS == b.RetiredAtMS && a.RetiredReason == b.RetiredReason && a.ReapIfEmpty == b.ReapIfEmpty &&
		a.ReapedAtMS == b.ReapedAtMS && a.ReapedRoot == b.ReapedRoot && a.ReapedUntilMS == b.ReapedUntilMS && a.ReapedBy == b.ReapedBy &&
		(ka == nil) == (kb == nil) && (ka == nil || *ka == *kb) &&
		(a.FanoutQuota == nil) == (b.FanoutQuota == nil) && (a.FanoutQuota == nil || *a.FanoutQuota == *b.FanoutQuota) && a.OwnerMade == b.OwnerMade && a.SuccessionOf == b.SuccessionOf && a.Kind == b.Kind
}

func (b *XwalBackend) ttlCommitted(id string, patch message.Patch) {
	if c, spoke := lifetimeOf(id, patch); spoke {
		b.mirrorLifetime(id, c)
	}
}

func (b *XwalBackend) mirrorFormLifetime(id string, snap form.Snapshot) {
	c := lifetimeOfForm(id, snap)
	cur, _ := b.Meta(id)
	if cur == nil {
		cur = &AriaMeta{}
	}
	probe := *cur
	c.applyTo(&probe, time.Now().UnixMilli())
	if sameLifetime(&probe, cur) {
		return
	}
	b.mirrorLifetime(id, c)
}

func (b *XwalBackend) lifetimeAtBirth(id string) {
	f, err := b.form(id)
	if err != nil {
		slog.Warn("lifetime: form unreadable at birth", "node", id, "err", err)
		return
	}
	b.mirrorFormLifetime(id, f.Read().Snapshot)
}

func (b *XwalBackend) mirrorLifetime(id string, c lifetimeChange) {
	now := time.Now().UnixMilli()
	var meta AriaMeta
	if err := b.UpdateMeta(id, func(m *AriaMeta) {
		if m.CreatedAtMS == 0 {
			m.CreatedAtMS = now
		}
		c.applyTo(m, now)
		meta = *m
	}); err != nil {
		slog.Warn("lifetime: sidecar unwritable", "node", id, "err", err)
		return
	}
	b.noteLifetime(id)
	if c.retired != nil || c.reapedRoot != nil || c.ttl != nil {
		b.livenessChanged(id, &meta)
	}
	if c.quotaSpoke || c.aliasSpoke {
		b.limitsChanged(id)
	}
	if c.ttl != nil {
		if *c.ttl > 0 {
			slog.Info("node lifetime set", "node", id, "ttl", *c.ttl,
				"expires", time.UnixMilli(meta.CreatedAtMS+meta.TTLMS))
		} else {
			slog.Info("node lifetime cleared", "node", id)
		}
	}
	if c.retired != nil {
		slog.Info("node retirement changed", "node", id, "retired", *c.retired != "", "reason", *c.retired)
	}
	if c.reapedRoot != nil {
		slog.Info("node reaped state changed", "node", id, "root", *c.reapedRoot)
	}
}

// ttlNoted holds only the nodes that carry a lifetime.
func (b *XwalBackend) noteLifetime(id string) {
	for {
		noted, err := b.Meta(id)
		if err != nil {
			return
		}
		b.ttlNoted(id, noted)
		now, err := b.Meta(id)
		if err != nil || noted == nil && now == nil || noted != nil && now != nil && sameLifetime(noted, now) {
			return
		}
	}
}

func (b *XwalBackend) ttlNoted(id string, meta *AriaMeta) {
	b.ttlMu.Lock()
	if b.ttl == nil {
		b.ttlMu.Unlock()
		return
	}
	if meta != nil && meta.TombstonedAtMS > 0 {
		if b.buried == nil {
			b.buried = map[string]bool{}
		}
		b.buried[id] = true
		b.buriedState.Store(buriedSome)
	}
	if e, ok := ttlEntryOf(id, meta); ok {
		e.LastAccessMS = max(e.LastAccessMS, b.access[id])
		b.ttl[id] = e
	} else {
		delete(b.ttl, id)
	}
	changed := b.reapedNotedLocked(id, meta)
	b.ttlMu.Unlock()
	if changed {
		b.reapedChanged()
	}
}

func ttlEntryOf(id string, meta *AriaMeta) (TTLEntry, bool) {
	if meta == nil {
		return TTLEntry{}, false
	}
	mayBeEmpty := meta.ReapIfEmpty && meta.MessageCount == 0
	if meta.TTLMS <= 0 && !mayBeEmpty {
		return TTLEntry{}, false
	}
	e := TTLEntry{
		ID:           id,
		CreatedAtMS:  meta.CreatedAtMS,
		RetiredAtMS:  meta.RetiredAtMS,
		LastAccessMS: meta.LastAccessMS,
		ReapedAtMS:   meta.ReapedAtMS,
		ReapIfEmpty:  mayBeEmpty,
	}
	if meta.TTLMS > 0 {
		e.TTL = time.Duration(meta.TTLMS) * time.Millisecond
		e.DeadlineMS = meta.CreatedAtMS + meta.TTLMS
		if e.LatestMS = meta.latestMS(); e.LatestMS > 0 {
			e.DeadlineMS = min(e.DeadlineMS, e.LatestMS)
		}
	}
	if meta.KeepaliveMS != nil {
		ka := time.Duration(*meta.KeepaliveMS) * time.Millisecond
		e.Keepalive = &ka
	}
	return e, true
}

const touchGranularity = 10 * time.Minute

func (b *XwalBackend) Touch(id string, at time.Time) {
	meta, err := b.Meta(id)
	if err != nil || meta == nil {
		return
	}
	ms := at.UnixMilli()
	b.ttlMu.Lock()
	if b.access == nil {
		b.access = map[string]int64{}
	}
	if ms > b.access[id] {
		b.access[id] = ms
	}
	if e, ok := b.ttl[id]; ok && ms > e.LastAccessMS {
		e.LastAccessMS = ms
		b.ttl[id] = e
	}
	b.ttlMu.Unlock()
	if ms-meta.LastAccessMS < touchGranularity.Milliseconds() {
		return
	}
	if err := b.UpdateMeta(id, func(m *AriaMeta) {
		if ms > m.LastAccessMS {
			m.LastAccessMS = ms
		}
	}); err != nil {
		slog.Warn("access stamp: sidecar unwritable", "node", id, "err", err)
	}
}

// TTLEntries scans the sidecar directory once; after that it is a map read
// kept current by every bound form commit that names the key.
func (b *XwalBackend) seedLifetimesLocked() {
	if b.ttl != nil {
		return
	}
	var reaped map[string]ReapedEntry
	b.ttl, reaped, b.buried = scanLifetimes(b.root)
	b.seedReapedLocked(reaped)
	if len(b.buried) > 0 {
		b.buriedState.Store(buriedSome)
	} else {
		b.buriedState.Store(buriedNone)
	}
	for id, e := range b.ttl {
		e.LastAccessMS = max(e.LastAccessMS, b.access[id])
		b.ttl[id] = e
	}
}

func (b *XwalBackend) TTLEntries() []TTLEntry {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	out := make([]TTLEntry, 0, len(b.ttl))
	for _, e := range b.ttl {
		out = append(out, e)
	}
	b.ttlMu.Unlock()
	return out
}

func (b *XwalBackend) TTLDue(nowMS int64) []TTLEntry {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	var due []TTLEntry
	for _, e := range b.ttl {
		if e.Due(nowMS) {
			due = append(due, e)
		}
	}
	return due
}

func (b *XwalBackend) TTLEntryOf(id string) (TTLEntry, bool) {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	e, ok := b.ttl[id]
	return e, ok
}

func (b *XwalBackend) TTLForget(ids ...string) {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	for _, id := range ids {
		delete(b.ttl, id)
	}
}

// ScanTTL reads the sidecars alone: no store opened, no lock taken, nothing
// woken, so it may run against a live daemon's store.
func ScanTTL(root string) map[string]TTLEntry {
	found, _, _ := scanLifetimes(root)
	return found
}

func scanLifetimes(root string) (map[string]TTLEntry, map[string]ReapedEntry, map[string]bool) {
	found := map[string]TTLEntry{}
	reaped := map[string]ReapedEntry{}
	buried := map[string]bool{}
	dir := filepath.Join(root, "_meta")
	ents, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("ttl scan", "dir", dir, "err", err)
		}
		return found, reaped, buried
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		meta, err := readJSON[AriaMeta](filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if meta.TombstonedAtMS > 0 {
			buried[id] = true
			continue
		}
		if entry, ok := ttlEntryOf(id, meta); ok {
			found[id] = entry
		}
		if entry, ok := reapedEntryOf(id, meta); ok {
			reaped[id] = entry
		}
	}
	return found, reaped, buried
}

func (b *XwalBackend) LastAccess(id string) int64 {
	b.ttlMu.Lock()
	ms := b.access[id]
	b.ttlMu.Unlock()
	if meta, _ := b.Meta(id); meta != nil {
		ms = max(ms, meta.LastAccessMS)
	}
	return ms
}

const SystemKeepKey = "system.keep"

func KeepSet(snap form.Snapshot) bool {
	raw, ok := snap.Get(SystemKeepKey)
	return ok && retiredValue(lifetimeString(raw))
}

func runtimeFrom(valueOf func(key string) (string, bool), key string) (string, bool) {
	now, nowSpoke := valueOf(key)
	legacy, _ := form.LegacyName(key)
	old, oldSpoke := valueOf(legacy)
	switch {
	case nowSpoke && (now != "" || !oldSpoke):
		return now, true
	case oldSpoke:
		return old, true
	}
	return "", false
}
