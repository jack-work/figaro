package routed

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/form"
	apimodels "github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
)

var routeWait = 3 * time.Second

type catalogCache struct {
	attempts      uint64
	completed     uint64
	authorized    []apimodels.CatalogSource
	upstream      string
	native        bool
	unstable      bool
	changedAt     time.Time
	used          atomic.Int64
	issued        uint64
	accepted      uint64
	generation    uint64
	credential    string
	hasCredential bool
	rejected      bool
	invalidate    func(uint64, []apimodels.CatalogSource)
	mu            sync.Mutex
	entries       map[string]apimodels.Entry
	fetched       time.Time
	tried         time.Time
	flight        chan struct{}
	lastErr       error
	etag          string
	listed        []catalog.Model
	sources       []apimodels.CatalogSource
	validated     time.Time
}

func newCatalogCache(entries map[string]apimodels.Entry) *catalogCache {
	if entries == nil {
		entries = map[string]apimodels.Entry{}
	}
	return &catalogCache{entries: entries}
}

func (c *catalogCache) lookup(model string) (apimodels.Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[model]
	return e, ok
}

func (c *catalogCache) empty() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries) == 0 && c.fetched.IsZero()
}

func (c *catalogCache) stale(now time.Time, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.validated
	if at.IsZero() {
		at = c.fetched
	}
	return now.Sub(at) >= ttl
}

func (c *catalogCache) seed(entries map[string]apimodels.Entry, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) > 0 || !c.fetched.IsZero() {
		return
	}
	c.entries, c.fetched = entries, at
}

func (c *catalogCache) store(entries map[string]apimodels.Entry, listed []catalog.Model, etag string, at time.Time) {
	c.storeEnvelope(entries, listed, nil, etag, at)
}

func (c *catalogCache) storeEnvelope(entries map[string]apimodels.Entry, listed []catalog.Model, sources []apimodels.CatalogSource, etag string, at time.Time, generation ...uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(generation) > 0 && c.generation != generation[0] {
		return false
	}
	if len(generation) > 1 {
		if generation[1] < c.completed {
			return false
		}
		c.completed = generation[1]
	}
	if c.unstable {
		return true
	}
	c.entries, c.fetched, c.validated, c.lastErr = entries, at, at, nil
	c.listed, c.sources, c.etag = listed, sources, etag
	c.authorized = append([]apimodels.CatalogSource(nil), sources...)
	c.rejected = false
	return true
}

func (p *Provider) CatalogSources() []apimodels.CatalogSource {
	p.cat.mu.Lock()
	defer p.cat.mu.Unlock()
	if !p.ownerCurrentLocked() {
		return nil
	}
	return append([]apimodels.CatalogSource(nil), p.cat.sources...)
}

func (c *catalogCache) validator() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listed == nil {
		return ""
	}
	return c.etag
}

func (c *catalogCache) revalidated(etag string, at time.Time, generation ...uint64) ([]catalog.Model, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(generation) > 0 && c.generation != generation[0] {
		return nil, false
	}
	if len(generation) > 1 && generation[1] < c.completed {
		return nil, false
	}
	if c.listed == nil {
		return nil, false
	}
	if etag == "" || c.etag != etag {
		return nil, false
	}
	if len(generation) > 1 {
		c.completed = generation[1]
	}
	c.validated, c.lastErr = at, nil
	if c.native {
		at = at.UTC().Truncate(time.Second)
		sources := append([]apimodels.CatalogSource(nil), c.sources...)
		for i := range sources {
			sources[i].ValidatedAt, sources[i].AttemptedAt = &at, &at
			sources[i].ErrorCode = nil
			sources[i].Stale = false
		}
		c.sources = sources
	}
	return c.listed, true
}

func (c *catalogCache) due(now time.Time, every time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tried.IsZero() && now.Sub(c.tried) < every {
		return false
	}
	c.tried = now
	return true
}

func (c *catalogCache) begin() (chan struct{}, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flight != nil {
		return c.flight, false
	}
	c.flight = make(chan struct{})
	return c.flight, true
}

func (c *catalogCache) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.lastErr = err
	}
	close(c.flight)
	c.flight = nil
}

func (c *catalogCache) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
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
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flight, c.flight != nil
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

func (p *Provider) ownerCurrentLocked() bool {
	return !p.cat.native || (!p.cat.unstable && p.owner.valid && p.owner.generation == p.cat.generation)
}

func (p *Provider) ownerCurrent() bool {
	p.cat.mu.Lock()
	current := p.ownerCurrentLocked()
	p.cat.mu.Unlock()
	if current {
		return true
	}
	_, _ = p.owner.Resolve()
	p.cat.mu.Lock()
	defer p.cat.mu.Unlock()
	return p.ownerCurrentLocked()
}

func (p *Provider) lookup(model string) (apimodels.Entry, bool) {
	if !p.ownerCurrent() {
		return apimodels.Entry{}, false
	}
	c := p.cat
	c.mu.Lock()
	defer c.mu.Unlock()
	if !p.ownerCurrentLocked() {
		return apimodels.Entry{}, false
	}
	e, ok := c.entries[model]
	return e, ok
}

func (p *Provider) remember(model string, e apimodels.Entry) {
	c := p.cat
	c.mu.Lock()
	defer c.mu.Unlock()
	if !p.ownerCurrentLocked() {
		return
	}
	if _, exists := c.entries[model]; !exists {
		c.entries[model] = e
	}
}

func (c *catalogCache) isUnstable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unstable
}

func (c *catalogCache) publishUnstable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unstable {
		c.rejected = false
	}
	return c.unstable
}
