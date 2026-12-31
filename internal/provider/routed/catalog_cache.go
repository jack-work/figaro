package routed

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/form"
	apimodels "github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/formguard"
	"github.com/jack-work/figaro/internal/provider"
)

var routeWait = 3 * time.Second

type catalogCache struct {
	upstream   string
	native     bool
	used       atomic.Int64
	form       provider.PresentForm
	records    sync.Map
	refs       atomic.Uint64
	attempts   atomic.Uint64
	tickets    atomic.Uint64
	resolving  atomic.Int64
	tried      atomic.Int64
	flight     atomic.Pointer[catalogFlight]
	lastErr    atomic.Pointer[catalogFailure]
	invalidate atomic.Pointer[func(uint64, []apimodels.CatalogSource)]
	view       atomic.Pointer[catalogView]

	beforeWrite func()
}

type catalogFlight struct {
	done chan struct{}
}

type catalogFailure struct {
	err error
	seq uint64
}

type catalogListing struct {
	entries    map[string]apimodels.Entry
	listed     []catalog.Model
	authorized []apimodels.CatalogSource
}

type ownerMark struct {
	generation uint64
	valid      bool
}

type catalogView struct {
	version       uint64
	snap          form.Snapshot
	generation    uint64
	accepted      uint64
	completed     uint64
	credential    string
	hasCredential bool
	unstable      bool
	rejected      bool
	changedAt     time.Time
	listingRef    uint64
	sourcesRef    uint64
	hasListed     bool
	etag          string
	fetched       time.Time
	validated     time.Time
	failure       string
	failureSeq    uint64
	entries       map[string]apimodels.Entry
	listed        []catalog.Model
	authorized    []apimodels.CatalogSource
	sources       []apimodels.CatalogSource
	owners        map[string]ownerMark
	branchRefs    []uint64
	evidenceRefs  map[string]uint64
	missing       bool
}

const (
	keyGeneration       = "generation"
	keyAccepted         = "accepted"
	keyCompleted        = "completed"
	keyCredential       = "credential"
	keyUnstable         = "unstable"
	keyChangedAt        = "changed_at"
	keyRejected         = "rejected"
	keyListing          = "listing"
	keySources          = "sources"
	keyHasListed        = "has_listed"
	keyEtag             = "etag"
	keyFetched          = "fetched"
	keyValidated        = "validated"
	keyFailure          = "failure"
	keyFailureSeq       = "failure_seq"
	keyWithdrawAll      = "withdraw_all"
	branchOwners        = "owners"
	branchRemembered    = "remembered"
	branchWithdrawn     = "withdrawn"
	branchEvidence      = "evidence"
	branchOverlay       = "overlay"
	keyOverlayAttempted = "overlay.attempted"
	keyOverlayValidated = "overlay.validated"
	keyOverlayError     = "overlay.error"
	keyOverlayStale     = "overlay.stale"
)

func catalogCacheOn(f provider.PresentForm) *catalogCache {
	return &catalogCache{form: f}
}

func (c *catalogCache) current() *catalogView {
	snap, version := c.form.Present()
	if v := c.view.Load(); v != nil && v.version == version {
		return v
	}
	v := c.decode(snap, version)
	for v.missing {
		next, at := c.form.Present()
		if at == version {
			break
		}
		snap, version = next, at
		v = c.decode(snap, version)
	}
	c.view.Store(v)
	return v
}

func (c *catalogCache) decode(snap form.Snapshot, version uint64) *catalogView {
	v := &catalogView{version: version, snap: snap, owners: map[string]ownerMark{}}
	remembered := map[string]uint64{}
	withdrawn := map[string]uint64{}
	evidence := map[string]uint64{}
	var withdrawAll uint64
	var overlayAttempted, overlayValidated int64
	var overlayError string
	var overlayStale, overlayStaleSet, overlay bool
	for key, raw := range snap.All() {
		switch {
		case key == keyGeneration:
			v.generation = rawUint(raw)
		case key == keyAccepted:
			v.accepted = rawUint(raw)
		case key == keyCompleted:
			v.completed = rawUint(raw)
		case key == keyCredential:
			v.credential, v.hasCredential = rawString(raw), true
		case key == keyUnstable:
			v.unstable = rawBool(raw)
		case key == keyRejected:
			v.rejected = rawBool(raw)
		case key == keyChangedAt:
			v.changedAt = rawTime(raw)
		case key == keyListing:
			v.listingRef = rawUint(raw)
		case key == keySources:
			v.sourcesRef = rawUint(raw)
		case key == keyHasListed:
			v.hasListed = rawBool(raw)
		case key == keyEtag:
			v.etag = rawString(raw)
		case key == keyFetched:
			v.fetched = rawTime(raw)
		case key == keyValidated:
			v.validated = rawTime(raw)
		case key == keyFailure:
			v.failure = rawString(raw)
		case key == keyFailureSeq:
			v.failureSeq = rawUint(raw)
		case key == keyWithdrawAll:
			withdrawAll = rawUint(raw)
		case key == keyOverlayAttempted:
			overlayAttempted, overlay = int64(rawUint(raw)), true
		case key == keyOverlayValidated:
			overlayValidated, overlay = int64(rawUint(raw)), true
		case key == keyOverlayError:
			overlayError, overlay = rawString(raw), true
		case key == keyOverlayStale:
			overlayStale, overlayStaleSet, overlay = rawBool(raw), true, true
		case strings.HasPrefix(key, branchOwners+"."):
			id, field, _ := strings.Cut(strings.TrimPrefix(key, branchOwners+"."), ".")
			m := v.owners[id]
			switch field {
			case "generation":
				m.generation = rawUint(raw)
			case "valid":
				m.valid = rawBool(raw)
			}
			v.owners[id] = m
		case strings.HasPrefix(key, branchRemembered+"."):
			remembered[strings.TrimPrefix(key, branchRemembered+".")] = rawUint(raw)
		case strings.HasPrefix(key, branchWithdrawn+"."):
			withdrawn[strings.TrimPrefix(key, branchWithdrawn+".")] = rawUint(raw)
		case strings.HasPrefix(key, branchEvidence+"."):
			evidence[strings.TrimPrefix(key, branchEvidence+".")] = rawUint(raw)
		}
	}
	v.evidenceRefs = evidence
	for _, ref := range remembered {
		v.branchRefs = append(v.branchRefs, ref)
	}
	for _, ref := range evidence {
		v.branchRefs = append(v.branchRefs, ref)
	}
	for _, ref := range append([]uint64{v.listingRef, v.sourcesRef}, v.branchRefs...) {
		if ref != 0 && c.record(ref) == nil {
			v.missing = true
		}
	}
	listing, _ := c.record(v.listingRef).(*catalogListing)
	if listing == nil {
		listing = &catalogListing{}
	}
	v.listed, v.authorized = listing.listed, listing.authorized
	v.entries = listing.entries
	if v.entries == nil {
		v.entries = map[string]apimodels.Entry{}
	}
	if len(remembered) > 0 || len(withdrawn) > 0 || withdrawAll > 0 {
		upstreams := map[string]uint64{}
		for hexed, at := range withdrawn {
			if up, err := hex.DecodeString(hexed); err == nil {
				upstreams[string(up)] = at
			}
		}
		gone := func(id string, before uint64) bool {
			if withdrawAll > 0 && before < withdrawAll {
				return true
			}
			for up, at := range upstreams {
				if before < at && strings.HasPrefix(id, up+"/") {
					return true
				}
			}
			return false
		}
		entries := make(map[string]apimodels.Entry, len(v.entries)+len(remembered))
		for id, e := range v.entries {
			if !gone(id, v.listingRef) {
				entries[id] = e
			}
		}
		refs := make([]string, 0, len(remembered))
		for hexed := range remembered {
			refs = append(refs, hexed)
		}
		sort.Slice(refs, func(i, j int) bool { return remembered[refs[i]] < remembered[refs[j]] })
		for _, hexed := range refs {
			raw, err := hex.DecodeString(hexed)
			if err != nil {
				continue
			}
			id, ref := string(raw), remembered[hexed]
			e, ok := c.record(ref).(apimodels.Entry)
			if _, exists := entries[id]; ok && !exists && !gone(id, ref) {
				entries[id] = e
			}
		}
		if len(withdrawn) > 0 || withdrawAll > 0 {
			listed := make([]catalog.Model, 0, len(v.listed))
			for _, row := range v.listed {
				if !gone(row.ID, v.listingRef) {
					listed = append(listed, row)
				}
			}
			v.listed = listed
		}
		v.entries = entries
	}
	sources, _ := c.record(v.sourcesRef).([]apimodels.CatalogSource)
	sources = append([]apimodels.CatalogSource(nil), sources...)
	if len(evidence) > 0 {
		hexes := make([]string, 0, len(evidence))
		for hexed := range evidence {
			hexes = append(hexes, hexed)
		}
		sort.Slice(hexes, func(i, j int) bool { return evidence[hexes[i]] < evidence[hexes[j]] })
		for _, hexed := range hexes {
			source, ok := c.record(evidence[hexed]).(apimodels.CatalogSource)
			if !ok {
				continue
			}
			found := false
			for i := range sources {
				if sources[i].Upstream == source.Upstream {
					sources[i] = source
					found = true
					break
				}
			}
			if !found {
				sources = append(sources, source)
			}
		}
	}
	if overlay {
		if len(sources) == 0 {
			sources = c.defaultSources()
		}
		for i := range sources {
			if overlayAttempted != 0 {
				at := time.Unix(0, overlayAttempted).UTC()
				sources[i].AttemptedAt = &at
			}
			if overlayValidated != 0 {
				at := time.Unix(0, overlayValidated).UTC()
				sources[i].ValidatedAt = &at
			}
			if overlayError != "" {
				code := overlayError
				sources[i].ErrorCode = &code
			} else if overlayValidated != 0 {
				sources[i].ErrorCode = nil
			}
			if overlayStaleSet {
				sources[i].Stale = overlayStale
			}
		}
	}
	v.sources = sources
	return v
}

func (c *catalogCache) defaultSources() []apimodels.CatalogSource {
	source, scope := "provider_models", "unproven"
	if c.native {
		source, scope = "chatgpt_native_models", "account_reported"
	}
	return []apimodels.CatalogSource{{Upstream: c.upstream, Source: source, Scope: scope, Persistence: "memory"}}
}

func (c *catalogCache) record(ref uint64) any {
	if ref == 0 {
		return nil
	}
	held, _ := c.records.Load(ref)
	return held
}

func (c *catalogCache) hold(value any) uint64 {
	ref := c.refs.Add(1)
	c.records.Store(ref, value)
	return ref
}

func (c *catalogCache) release(refs ...uint64) {
	for _, ref := range refs {
		if ref != 0 {
			c.records.Delete(ref)
		}
	}
}

type catalogWrite struct {
	set        map[string]json.RawMessage
	remove     []string
	guards     []formguard.Guard
	held       []uint64
	supersedes []uint64
}

func (w *catalogWrite) hold(c *catalogCache, key string, value any) uint64 {
	ref := c.hold(value)
	w.held = append(w.held, ref)
	w.put(key, ref)
	return ref
}

func (w *catalogWrite) replaces(v *catalogView) *catalogWrite {
	w.supersedes = append(append(w.supersedes, v.listingRef, v.sourcesRef), v.branchRefs...)
	return w
}

func newCatalogWrite() *catalogWrite {
	return &catalogWrite{set: map[string]json.RawMessage{}}
}

func (w *catalogWrite) put(key string, value any) *catalogWrite {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	w.set[key] = raw
	return w
}

func (w *catalogWrite) drop(keys ...string) *catalogWrite {
	w.remove = append(w.remove, keys...)
	return w
}

func (w *catalogWrite) absent(key string) *catalogWrite {
	w.guards = append(w.guards, formguard.Guard{Key: key, Present: true, Absent: true})
	return w
}

func (w *catalogWrite) below(key string, n uint64) *catalogWrite {
	w.guards = append(w.guards, formguard.Guard{Key: key, Present: true, Below: n})
	return w
}

func (w *catalogWrite) holds(key string, v *catalogView) *catalogWrite {
	w.guards = append(w.guards, viewGuard(v, key))
	return w
}

func viewGuard(v *catalogView, key string) formguard.Guard {
	raw, ok := v.snap.Get(key)
	if !ok {
		return formguard.Guard{Key: key, Present: true, Absent: true}
	}
	return formguard.Guard{Key: key, Present: true, Equal: raw}
}

func (c *catalogCache) apply(v *catalogView, w *catalogWrite) error {
	if c.beforeWrite != nil {
		c.beforeWrite()
	}
	patch := form.Build(v.snap, w.set, w.remove)
	guards := w.guards
	for key := range w.set {
		if _, carried := patch.Entry(key); !carried {
			guards = append(guards, viewGuard(v, key))
		}
	}
	for _, key := range w.remove {
		if _, carried := patch.Entry(key); !carried {
			guards = append(guards, viewGuard(v, key))
		}
	}
	_, err := c.form.ApplyPresent(patch, guards)
	if err != nil {
		c.release(w.held...)
		if _, at := c.form.Present(); isGuard(err) && at == v.version {
			return fmt.Errorf("catalog: a write refused on the view it was built from: %v", err)
		}
		return err
	}
	c.release(w.supersedes...)
	return nil
}

func (c *catalogCache) failureMark(w *catalogWrite, code string) {
	w.put(keyFailure, code).put(keyFailureSeq, c.refs.Add(1))
}

func (c *catalogCache) lookup(model string) (apimodels.Entry, bool) {
	e, ok := c.current().entries[model]
	return e, ok
}

func (c *catalogCache) empty() bool {
	v := c.current()
	return len(v.entries) == 0 && v.fetched.IsZero()
}

func (c *catalogCache) stale(now time.Time, ttl time.Duration) bool {
	v := c.current()
	at := v.validated
	if at.IsZero() {
		at = v.fetched
	}
	return now.Sub(at) >= ttl
}

func (c *catalogCache) seed(entries map[string]apimodels.Entry, at time.Time) {
	v := c.current()
	if len(v.entries) > 0 || !v.fetched.IsZero() {
		return
	}
	w := newCatalogWrite().holds(keyListing, v)
	w.hold(c, keyListing, &catalogListing{entries: entries})
	if !at.IsZero() {
		w.put(keyFetched, nanos(at))
	}
	_ = c.apply(v, w)
}

func (c *catalogCache) store(entries map[string]apimodels.Entry, listed []catalog.Model, etag string, at time.Time) {
	c.storeEnvelope(entries, listed, nil, etag, at)
}

func (c *catalogCache) storeEnvelope(entries map[string]apimodels.Entry, listed []catalog.Model, sources []apimodels.CatalogSource, etag string, at time.Time, generation ...uint64) bool {
	for {
		v := c.current()
		if len(generation) > 0 && v.generation != generation[0] {
			return false
		}
		if len(generation) > 1 && generation[1] < v.completed {
			return false
		}
		w := newCatalogWrite().holds(keyUnstable, v)
		if len(generation) > 0 {
			w.holds(keyGeneration, v)
		}
		if len(generation) > 1 {
			w.below(keyCompleted, generation[1]+1).put(keyCompleted, generation[1])
		}
		if v.unstable {
			if len(w.set) == 0 {
				return true
			}
			if err := c.apply(v, w); err == nil || !isGuard(err) {
				return err == nil
			}
			continue
		}
		w.hold(c, keyListing, &catalogListing{entries: entries, listed: listed, authorized: append([]apimodels.CatalogSource(nil), sources...)})
		if sources != nil {
			w.hold(c, keySources, append([]apimodels.CatalogSource(nil), sources...))
		} else {
			w.put(keySources, 0)
		}
		w.replaces(v).put(keyHasListed, listed != nil).put(keyEtag, etag).
			put(keyFetched, nanos(at)).put(keyValidated, nanos(at)).put(keyRejected, false).
			drop(branchRemembered, branchWithdrawn, branchEvidence, branchOverlay, keyWithdrawAll)
		c.failureMark(w, "")
		err := c.apply(v, w)
		if err == nil {
			return true
		}
		if !isGuard(err) {
			return false
		}
	}
}

func (c *catalogCache) overtaken(generation, attempt uint64) ([]catalog.Model, bool) {
	v := c.current()
	if v.generation != generation || attempt >= v.completed || !v.hasListed || v.rejected {
		return nil, false
	}
	return v.listed, true
}

func isGuard(err error) bool {
	return errors.Is(err, formguard.ErrGuard)
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func (p *Provider) CatalogSources() []apimodels.CatalogSource {
	v := p.cat.current()
	if !p.ownerCurrentIn(v) {
		return nil
	}
	return append([]apimodels.CatalogSource(nil), v.sources...)
}

func (c *catalogCache) validator() string {
	v := c.current()
	if !v.hasListed {
		return ""
	}
	return v.etag
}

func (c *catalogCache) revalidated(etag string, at time.Time, attempt ...uint64) ([]catalog.Model, bool) {
	for {
		v := c.current()
		if len(attempt) > 0 && attempt[0] < v.completed {
			return nil, false
		}
		if !v.hasListed {
			return nil, false
		}
		if etag == "" || v.etag != etag {
			return nil, false
		}
		w := newCatalogWrite().holds(keyEtag, v).put(keyValidated, nanos(at))
		if len(attempt) > 0 {
			w.below(keyCompleted, attempt[0]+1).put(keyCompleted, attempt[0])
		}
		c.failureMark(w, "")
		if c.native {
			stamp := at.UTC().Truncate(time.Second).UnixNano()
			w.put(keyOverlayValidated, stamp).put(keyOverlayAttempted, stamp).put(keyOverlayStale, false).drop(keyOverlayError)
		}
		err := c.apply(v, w)
		if err == nil {
			return v.listed, true
		}
		if !isGuard(err) {
			return nil, false
		}
	}
}

func (c *catalogCache) due(now time.Time, every time.Duration) bool {
	held := c.tried.Load()
	if held != 0 && now.Sub(time.Unix(0, held)) < every {
		return false
	}
	return c.tried.CompareAndSwap(held, now.UnixNano())
}

func (c *catalogCache) begin() (chan struct{}, bool) {
	mine := &catalogFlight{done: make(chan struct{})}
	for {
		if c.flight.CompareAndSwap(nil, mine) {
			return mine.done, true
		}
		if held := c.flight.Load(); held != nil {
			return held.done, false
		}
	}
}

func (c *catalogCache) end(err error) {
	if err != nil {
		c.lastErr.Store(&catalogFailure{err: err, seq: c.refs.Add(1)})
	}
	held := c.flight.Swap(nil)
	if held != nil {
		close(held.done)
	}
}

func (c *catalogCache) failure() error {
	v := c.current()
	if held := c.lastErr.Load(); held != nil && held.seq > v.failureSeq {
		return held.err
	}
	if v.failure != "" {
		return &catalogScopeError{Code: v.failure}
	}
	return nil
}

func (p *Provider) seedFromIR(snap form.Snapshot) {
	if p.spec.Catalog == "" || p.nativeCatalog() {
		return
	}
	provs, err := apimodels.Providers(snap)
	if err != nil {
		return
	}
	known := provs[p.spec.Name]
	if known.Catalogs != nil {
		return
	}
	flat := known.Flat()
	if len(flat) == 0 {
		return
	}
	p.cat.seed(flat, time.UnixMilli(known.RefreshedAt))
}

func (p *Provider) Warm() {
	if p.spec.Catalog != "" && p.cat.stale(p.now(), catalogTTL) {
		p.refreshCatalog(catalogRetry)
	}
}

func (p *Provider) refreshCatalog(every time.Duration) <-chan struct{} {
	if flight, started := p.cat.inFlight(); started {
		return flight
	}
	if !p.cat.due(p.now(), every) {
		return nil
	}
	flight, mine := p.cat.begin()
	if !mine {
		return flight
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), catalogTimeout)
		defer cancel()
		_, err := p.fetchCatalog(ctx)
		if err != nil {
			slog.Warn("provider catalog refresh failed; routing by what is known", "provider", p.spec.Name, "err", err)
		}
		p.cat.end(err)
	}()
	return flight
}

func (c *catalogCache) inFlight() (chan struct{}, bool) {
	if held := c.flight.Load(); held != nil {
		return held.done, true
	}
	return nil, false
}

func (p *Provider) awaitCatalog(ctx context.Context) error {
	flight := p.refreshCatalog(catalogRetry)
	if flight == nil {
		if err := p.cat.failure(); err != nil {
			return err
		}
		return nil
	}
	t := time.NewTimer(routeWait)
	defer t.Stop()
	select {
	case <-flight:
		return p.cat.failure()
	case <-t.C:
		return fmt.Errorf("the model catalog did not answer within %s", routeWait)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Provider) ownerCurrentIn(v *catalogView) bool {
	if !p.cat.native {
		return true
	}
	mark, ok := v.owners[p.owner.id]
	return ok && !v.unstable && mark.valid && mark.generation == v.generation
}

func (p *Provider) ownerCurrent() bool {
	if p.ownerCurrentIn(p.cat.current()) {
		return true
	}
	_, _ = p.owner.Resolve()
	return p.ownerCurrentIn(p.cat.current())
}

func (p *Provider) lookup(model string) (apimodels.Entry, bool) {
	if !p.ownerCurrent() {
		return apimodels.Entry{}, false
	}
	v := p.cat.current()
	if !p.ownerCurrentIn(v) {
		return apimodels.Entry{}, false
	}
	e, ok := v.entries[model]
	return e, ok
}

func (p *Provider) remember(model string, e apimodels.Entry) {
	c := p.cat
	v := c.current()
	if !p.ownerCurrentIn(v) {
		return
	}
	if _, exists := v.entries[model]; exists {
		return
	}
	key := branchRemembered + "." + hex.EncodeToString([]byte(model))
	w := newCatalogWrite().absent(key).holds(keyGeneration, v)
	w.hold(c, key, e)
	if c.native {
		w.holds(branchOwners+"."+p.owner.id+".valid", v).holds(branchOwners+"."+p.owner.id+".generation", v).holds(keyUnstable, v)
	}
	_ = c.apply(v, w)
}

func (c *catalogCache) isUnstable() bool {
	return c.current().unstable
}

func (c *catalogCache) publishUnstable() bool {
	for {
		v := c.current()
		if !v.unstable {
			return false
		}
		if !v.rejected {
			return true
		}
		err := c.apply(v, newCatalogWrite().holds(keyUnstable, v).put(keyRejected, false))
		if err == nil || !isGuard(err) {
			return true
		}
	}
}

func rawUint(raw json.RawMessage) uint64 {
	n, _ := strconv.ParseUint(string(raw), 10, 64)
	return n
}

func rawBool(raw json.RawMessage) bool { return string(raw) == "true" }

func rawString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func rawTime(raw json.RawMessage) time.Time {
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}
