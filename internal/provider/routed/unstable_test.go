package routed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider"
)

func nativeDaemonSeam(t *testing.T, token func() (string, error)) (*modelcat.Catalog, *atomic.Int32, string) {
	t.Helper()
	freshCatalogOwners(t)
	var gets atomic.Int32
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		gets.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"future"}]}`)), Request: req}, nil
	})}
	t.Cleanup(func() { catalogClient = held })
	spec := Spec{Name: t.Name(), BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}
	c := modelcat.New(modelcat.Config{Build: func(string) (provider.Provider, error) {
		return newTested(spec, provider.Knobs{}, ownerResolver{resolve: token}, nil)
	}})
	return c, &gets, spec.Name
}

func TestANativeCatalogRecoversOnceCredentialChurnStops(t *testing.T) {
	clock := useCatalogClock(t)
	var current atomic.Value
	current.Store("account-a")
	var refuse atomic.Bool
	c, _, name := nativeDaemonSeam(t, func() (string, error) {
		if refuse.CompareAndSwap(true, false) {
			return "", &auth.NotSignedInError{Provider: "fixture"}
		}
		return current.Load().(string), nil
	})
	require.NoError(t, c.Refresh(context.Background(), name))
	for _, next := range []string{"account-b", "account-a"} {
		current.Store(next)
		clock.advance(time.Second)
		require.NoError(t, c.Refresh(context.Background(), name))
	}
	refuse.Store(true)
	require.NoError(t, c.Refresh(context.Background(), name))
	_, found := models.Lookup(c.Snapshot(), name, "future")
	require.False(t, found, "a sign-in refusal during churn left the native rows published")
	clock.advance(time.Second)
	require.NoError(t, c.Refresh(context.Background(), name))
	_, found = models.Lookup(c.Snapshot(), name, "future")
	require.True(t, found, "the same credential returned during churn but its listing was not published")
	clock.advance(2 * catalogChurn)
	require.NoError(t, c.Refresh(context.Background(), name))
	require.NoError(t, c.Refresh(context.Background(), name))
	_, found = models.Lookup(c.Snapshot(), name, "future")
	require.True(t, found, "the native catalog stayed withdrawn after churn stopped")
	p, err := newTested(Spec{Name: name, BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}, provider.Knobs{}, staticToken("account-a"), nil)
	require.NoError(t, err)
	require.False(t, p.cat.isUnstable(), "instability never decayed")
	_, warm := p.lookup("future")
	require.True(t, warm, "caching did not resume once the credential was stable")
}

func TestAMintingResolverStillPublishesEachNativeListing(t *testing.T) {
	useCatalogClock(t)
	var mints atomic.Int32
	var refuse atomic.Bool
	c, gets, name := nativeDaemonSeam(t, func() (string, error) {
		if refuse.CompareAndSwap(true, false) {
			return "", &auth.NotSignedInError{Provider: "fixture"}
		}
		return fmt.Sprintf("minted-%d", mints.Add(1)), nil
	})
	for i := 0; i < 4; i++ {
		_ = c.Refresh(context.Background(), name)
	}
	_, found := models.Lookup(c.Snapshot(), name, "future")
	require.True(t, found, "a per-call minting resolver published nothing")
	refuse.Store(true)
	_ = c.Refresh(context.Background(), name)
	_, found = models.Lookup(c.Snapshot(), name, "future")
	require.False(t, found, "a sign-in refusal left the native rows published")
	for i := 0; i < 2; i++ {
		_ = c.Refresh(context.Background(), name)
	}
	_, found = models.Lookup(c.Snapshot(), name, "future")
	require.True(t, found, "minting resumed after the refusal but nothing was published again")
	require.Positive(t, gets.Load())
}
