package modelcat

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/stretchr/testify/require"
)

type publicationOwnerFixture struct {
	*fakeProvider
	generation atomic.Uint64
	current    atomic.Bool
	registered chan func(uint64, []models.CatalogSource)
}

func (p *publicationOwnerFixture) SetCatalogInvalidation(callback func(uint64, []models.CatalogSource)) {
	p.registered <- callback
}
func (p *publicationOwnerFixture) CatalogAuthority() (uint64, bool) {
	return p.generation.Load(), p.current.Load()
}

func TestObservedOwnerRotationWithdrawsPublishedCatalogAndIgnoresOldCallbacks(t *testing.T) {
	fixture := func(id string) *publicationOwnerFixture {
		p := &publicationOwnerFixture{fakeProvider: &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: id}}}, registered: make(chan func(uint64, []models.CatalogSource), 2)}
		p.current.Store(true)
		return p
	}
	old, fresh := fixture("old"), fixture("new")
	var active atomic.Pointer[publicationOwnerFixture]
	active.Store(old)
	c := New(Config{Build: func(string) (provider.Provider, error) { return active.Load(), nil }})
	defer func() { c.stopWanting(); c.wg.Wait() }()
	require.NoError(t, c.Refresh(context.Background(), "gw"))
	oldCallback := <-old.registered
	_, found := models.Lookup(c.Snapshot(), "gw", "old")
	require.True(t, found)
	active.Store(fresh)
	fresh.generation.Store(3)
	require.NoError(t, c.Refresh(context.Background(), "gw"))
	freshCallback := <-fresh.registered
	code := "authentication_required"
	sources := []models.CatalogSource{{Upstream: "seat", Source: "provider_models", Scope: "unproven", Persistence: "memory", ErrorCode: &code, Stale: true}}
	oldCallback(99, sources)
	waitFor(t, func() bool { return !c.inflight("gw") })
	_, found = models.Lookup(c.Snapshot(), "gw", "new")
	require.True(t, found, "a replaced publisher's callback withdrew the current publication")
	freshCallback(3, sources)
	waitFor(t, func() bool { return !c.inflight("gw") })
	_, found = models.Lookup(c.Snapshot(), "gw", "new")
	require.True(t, found, "delayed callback for a now-validated generation must not withdraw new publication")
	fresh.current.Store(false)
	fresh.generation.Store(4)
	freshCallback(4, sources)
	require.Eventually(t, func() bool { _, found := models.Lookup(c.Snapshot(), "gw", "new"); return !found }, time.Second, time.Millisecond)
	all, err := models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Equal(t, sources, all["gw"].Catalogs)
	require.Empty(t, all["gw"].Flat())
	require.Equal(t, int32(1), fresh.calls.Load(), "withdrawal must not cause another metadata or inference request")
}
