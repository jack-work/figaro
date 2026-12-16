package routed

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/provider"
)

type steppedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *steppedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *steppedClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func useCatalogClock(t *testing.T) *steppedClock {
	t.Helper()
	clock := &steppedClock{now: time.Date(2031, 5, 2, 12, 0, 0, 0, time.UTC)}
	held := catalogClock
	catalogClock = clock.Now
	t.Cleanup(func() { catalogClock = held })
	return clock
}

func TestTheRegistryKeyHoldsNoHeaderValueAndEvictsIdleCatalogs(t *testing.T) {
	clock := useCatalogClock(t)
	freshCatalogOwners(t)
	spec := func(account string) Spec {
		return Spec{Name: t.Name(), BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses,
			Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}, Headers: map[string]string{"ChatGPT-Account-Id": account}}
	}
	first, err := newTested(spec("fixture-account-one"), provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	catalogOwners.Range(func(key, _ any) bool {
		_, digest := key.([32]byte)
		require.True(t, digest, "registry key is not a digest")
		require.NotContains(t, fmt.Sprintf("%x %s", key, fmt.Sprint(key)), "fixture-account-one")
		return true
	})
	again, err := newTested(spec("fixture-account-one"), provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	require.Same(t, first.cat, again.cat)
	clock.advance(catalogIdle + time.Minute)
	_, err = newTested(spec("fixture-account-two"), provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	later, err := newTested(spec("fixture-account-one"), provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	require.NotSame(t, first.cat, later.cat, "an idle catalog was never evicted")
}
