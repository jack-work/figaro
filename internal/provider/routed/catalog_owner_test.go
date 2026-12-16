package routed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/stretchr/testify/require"
)

func nowForOwnerTest() time.Time { return time.Unix(2000, 0) }

type ownerResolver struct {
	resolve    func() (string, error)
	invalidate func(string) error
}

func (r ownerResolver) Resolve() (string, error) { return r.resolve() }
func (r ownerResolver) Invalidate(token string) error {
	if r.invalidate != nil {
		return r.invalidate(token)
	}
	return nil
}

func TestCatalogOwnerRejectsSlowOldResolveCompletion(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	o := newCatalogOwner(ownerResolver{resolve: func() (string, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			return "synthetic-old", nil
		}
		return "synthetic-new", nil
	}}, "fixture\x00"+chatgptNativeBase)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = o.Resolve() }()
	<-entered
	token, err := o.Resolve()
	require.NoError(t, err)
	generation, err := o.credentialGeneration(token)
	require.NoError(t, err)
	o.cache.store(map[string]models.Entry{"new": {}}, []catalog.Model{{ID: "new"}}, "", nowForOwnerTest())
	close(release)
	<-done
	_, err = o.credentialGeneration("synthetic-old")
	require.Error(t, err)
	current, err := o.credentialGeneration("synthetic-new")
	require.NoError(t, err)
	require.Equal(t, generation, current)
	_, found := o.cache.lookup("new")
	require.True(t, found)
}

func TestCanceledStalledResolveCannotAffectReplacementPublication(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var resolves, gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gets.Add(1); fmt.Fprint(w, `{"data":[{"id":"new"}]}`) }))
	defer srv.Close()
	resolver := ownerResolver{resolve: func() (string, error) {
		if resolves.Add(1) == 1 {
			close(entered)
			<-release
			return "synthetic-old", nil
		}
		return "synthetic-new", nil
	}}
	p, err := newTested(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, resolver, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := p.Models(ctx); done <- err }()
	<-entered
	cancel()
	select {
	case <-done:
		t.Fatal("contextless Resolve cannot complete before its release")
	default:
	}
	replacement, err := newTested(p.spec, p.knobs, p.resolver, nil)
	require.NoError(t, err)
	listed, err := replacement.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	close(release)
	require.Error(t, <-done)
	_, found := replacement.cat.lookup("new")
	require.True(t, found)
	_, current := replacement.CatalogAuthority()
	require.True(t, current)
	require.Equal(t, int32(1), gets.Load())
}

func freshCatalogOwners(t *testing.T) {
	t.Helper()
	clear := func() {
		catalogOwners.Range(func(k, _ any) bool { catalogOwners.Delete(k); return true })
	}
	clear()
	t.Cleanup(clear)
}

func TestNativeBuildsShareAWarmCatalogButNeverAcrossCredentials(t *testing.T) {
	freshCatalogOwners(t)
	var gets atomic.Int32
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		gets.Add(1)
		body := fmt.Sprintf(`{"models":[{"slug":"%s-only"}]}`, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	t.Cleanup(func() { catalogClient = held })
	spec := Spec{Name: t.Name(), BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}
	build := func(token string) *Provider {
		p, err := newTested(spec, provider.Knobs{}, staticToken(token), nil)
		require.NoError(t, err)
		return p
	}
	first, second := build("account-a"), build("account-a")
	require.Same(t, first.cat, second.cat)
	_, err := first.Models(context.Background())
	require.NoError(t, err)
	_, warm := second.lookup("account-a-only")
	require.True(t, warm, "a second Build with the same credential must reuse the warm catalog")
	require.Equal(t, int32(1), gets.Load())

	a, b := build("account-a"), build("account-b")
	for round := 0; round < 3; round++ {
		for _, side := range []struct {
			p      *Provider
			mine   string
			theirs string
		}{{a, "account-a-only", "account-b-only"}, {b, "account-b-only", "account-a-only"}} {
			listed, err := side.p.Models(context.Background())
			require.NoError(t, err)
			require.Len(t, listed, 1)
			require.Equal(t, side.mine, listed[0].ID)
			_, leaked := side.p.lookup(side.theirs)
			require.False(t, leaked, "round %d: %s read another credential's row", round, side.mine)
			for _, s := range side.p.CatalogSources() {
				require.Nil(t, s.ErrorCode)
			}
		}
		_, foreign := a.lookup("account-b-only")
		require.False(t, foreign, "round %d: a figaro read rows another credential published", round)
	}
}

func TestNativeOwnerNeverSeedsFromPersistedIR(t *testing.T) {
	freshCatalogOwners(t)
	spec := Spec{Name: t.Name(), BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}
	p, err := newTested(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	p.seedFromIR(persistedIR(t, spec.Name, nowForOwnerTest(), "old"))
	require.True(t, p.cat.empty())
	_, current := p.CatalogAuthority()
	require.False(t, current, "a native owner starts without authority")
}

func TestChangedCatalogConfigurationIsolatesInflightPublication(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Catalog-Dialect") == "old" {
			close(entered)
			<-release
			fmt.Fprint(w, `{"data":[{"id":"old"}]}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"new"}]}`)
	}))
	defer srv.Close()
	spec := Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Headers: map[string]string{"X-Catalog-Dialect": "old"}, Mapping: catalog.Mapping{List: "data"}}
	p, err := newTested(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	changed := spec
	changed.Headers = map[string]string{"X-Catalog-Dialect": "new"}
	q, err := newTested(changed, provider.Knobs{}, p.resolver, nil)
	require.NoError(t, err)
	require.NotSame(t, p.cat, q.cat)
	_, err = q.Models(context.Background())
	require.NoError(t, err)
	close(release)
	require.NoError(t, <-done)
	_, old := q.cat.lookup("old")
	require.False(t, old)
	_, fresh := q.cat.lookup("new")
	require.True(t, fresh)
}

func TestOwnerConfigurationComparisonKeepsAnImmutableCopy(t *testing.T) {
	spec := Spec{Name: t.Name(), BaseURL: func() string { return "http://invalid.example" }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}, Headers: map[string]string{"X-Dialect": "one"}}
	p, err := newTested(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	spec.Headers["X-Dialect"] = "two"
	q, err := newTested(spec, provider.Knobs{}, p.resolver, nil)
	require.NoError(t, err)
	require.NotSame(t, p.cat, q.cat)
	for _, change := range []func(*Spec){
		func(s *Spec) { s.Catalog = "/models?version=two" },
		func(s *Spec) { s.Mapping.ID = []string{"slug"} },
		func(s *Spec) { s.Overrides = map[string]catalog.Override{"future": {Context: 123}} },
	} {
		next := q.spec
		change(&next)
		changed, err := newTested(next, provider.Knobs{}, q.resolver, nil)
		require.NoError(t, err)
		require.NotSame(t, q.cat, changed.cat)
	}
}

func nativeOwnerFixture(t *testing.T, resolver auth.TokenResolver, respond func(n int32) (int, string)) *Provider {
	t.Helper()
	freshCatalogOwners(t)
	var calls atomic.Int32
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		status, body := respond(calls.Add(1))
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	t.Cleanup(func() { catalogClient = held })
	p, err := newTested(Spec{Name: t.Name(), BaseURL: func() string { return chatgptNativeBase }, Catalog: chatgptNativeCatalog, Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}, provider.Knobs{}, resolver, nil)
	require.NoError(t, err)
	return p
}

func TestCatalogInvalidationDuringFetchCannotPublishOldRows(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var token atomic.Value
	token.Store("synthetic-a")
	p := nativeOwnerFixture(t, ownerResolver{resolve: func() (string, error) { return token.Load().(string), nil }}, func(int32) (int, string) {
		close(entered)
		<-release
		return 200, `{"models":[{"slug":"old"}]}`
	})
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	require.NoError(t, p.resolver.Invalidate("synthetic-a"))
	token.Store("synthetic-b")
	close(release)
	require.Error(t, <-done)
	_, found := p.cat.lookup("old")
	require.False(t, found)
	_, current := p.CatalogAuthority()
	require.False(t, current)
}

func TestLateOldGenerationAuthErrorCannotQuarantineNewSuccess(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var token atomic.Value
	token.Store("synthetic-a")
	p := nativeOwnerFixture(t, ownerResolver{resolve: func() (string, error) { return token.Load().(string), nil }}, func(n int32) (int, string) {
		if n == 1 {
			close(entered)
			<-release
			return 403, ""
		}
		return 200, `{"models":[{"slug":"new"}]}`
	})
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	token.Store("synthetic-b")
	listed, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	close(release)
	require.Error(t, <-done)
	_, found := p.lookup("new")
	require.True(t, found)
	_, current := p.CatalogAuthority()
	require.True(t, current)
	for _, s := range p.CatalogSources() {
		require.Nil(t, s.ErrorCode)
	}
}

func TestLateTypedFailureCannotWithdrawANewerSuccess(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	status := `{"upstream":"seat","source":"chatgpt_native_models","scope":"account_reported","fetched_at":null,"validated_at":null,"attempted_at":"2031-05-02T12:00:00Z","stale":true,"complete":false,"error_code":"authentication_required","persistence":"memory"}`
	healthy := `{"upstream":"seat","source":"chatgpt_native_models","scope":"account_reported","fetched_at":"2031-05-02T12:00:00Z","validated_at":"2031-05-02T12:00:00Z","attempted_at":"2031-05-02T12:00:00Z","stale":false,"complete":true,"error_code":null,"persistence":"memory"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"object":"list","data":[{"id":"seat/old"}],"rou2_catalogs":[`+healthy+`]}`)
		case 2:
			close(entered)
			<-release
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"object":"list","data":[],"rou2_catalogs":[`+status+`],"error":{"type":"rou2_error","code":"subscription_catalog_unavailable","message":"synthetic","param":null}}`)
		default:
			fmt.Fprint(w, `{"object":"list","data":[{"id":"seat/new"}],"rou2_catalogs":[`+healthy+`]}`)
		}
	}))
	defer srv.Close()
	p, err := newTested(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	_, err = p.Models(context.Background())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	_, err = p.Models(context.Background())
	require.NoError(t, err)
	close(release)
	require.ErrorContains(t, <-done, "subscription_catalog_unavailable")
	_, found := p.cat.lookup("seat/new")
	require.True(t, found, "an older attempt's 503 withdrew a newer success")
	sources := p.CatalogSources()
	require.Len(t, sources, 1)
	require.Nil(t, sources[0].ErrorCode)
}

func TestANativeCatalogOnAMintingResolverStopsCachingInsteadOfThrashing(t *testing.T) {
	var mints, gets atomic.Int32
	minting := ownerResolver{resolve: func() (string, error) { return fmt.Sprintf("minted-%d", mints.Add(1)), nil }}
	p := nativeOwnerFixture(t, minting, func(n int32) (int, string) {
		gets.Add(1)
		return 200, `{"models":[{"slug":"future"}]}`
	})
	var callbacks atomic.Int32
	p.SetCatalogInvalidation(func(uint64, []models.CatalogSource) { callbacks.Add(1) })
	for i := 0; i < 4; i++ {
		listed, err := p.Models(context.Background())
		if i < 2 {
			continue
		}
		require.NoError(t, err, "listing %d after churn is detected", i)
		require.Len(t, listed, 1, "each listing answers from its own fetch")
	}
	require.True(t, p.cat.isUnstable())
	_, served := p.lookup("future")
	require.False(t, served, "an unstable native catalog never serves warm rows")
	require.True(t, p.cat.empty(), "an unstable native catalog keeps no cache")
	before := callbacks.Load()
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Equal(t, before, callbacks.Load(), "an unstable native catalog stops re-firing withdrawals")
	require.LessOrEqual(t, before, int32(1))
}
