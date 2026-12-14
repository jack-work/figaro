package routed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/models"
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
	}}, "fixture\x00https://invalid.example")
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
	p, err := New(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, resolver, nil)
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
	replacement, err := New(p.spec, p.knobs, p.resolver, nil)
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

func TestOwnerReplacementHasNoNameBaseOrIRAuthority(t *testing.T) {
	spec := Spec{Name: t.Name(), BaseURL: func() string { return "https://chatgpt.com/backend-api/codex" }, Catalog: "/models?client_version=0.177.4", Default: Responses, Mapping: catalog.Mapping{List: "models", ID: []string{"slug"}}}
	p, err := New(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	p.cat.store(map[string]models.Entry{"old": {}}, []catalog.Model{{ID: "old"}}, "tag", nowForOwnerTest())
	q, err := New(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	require.NotSame(t, p.cat, q.cat)
	require.NotEqual(t, p.owner.scope, q.owner.scope)
	q.seedFromIR(persistedIR(t, spec.Name, nowForOwnerTest(), "old"))
	require.True(t, q.cat.empty())
	reused, err := New(spec, provider.Knobs{}, p.resolver, nil)
	require.NoError(t, err)
	require.Same(t, p.cat, reused.cat)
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
	p, err := New(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	changed := spec
	changed.Headers = map[string]string{"X-Catalog-Dialect": "new"}
	q, err := New(changed, provider.Knobs{}, p.resolver, nil)
	require.NoError(t, err)
	require.NotSame(t, p.cat, q.cat)
	require.NotEqual(t, p.owner.scope, q.owner.scope)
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
	p, err := New(spec, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	spec.Headers["X-Dialect"] = "two"
	q, err := New(spec, provider.Knobs{}, p.resolver, nil)
	require.NoError(t, err)
	require.NotSame(t, p.cat, q.cat)
	for _, change := range []func(*Spec){
		func(s *Spec) { s.Catalog = "/models?version=two" },
		func(s *Spec) { s.Mapping.ID = []string{"slug"} },
		func(s *Spec) { s.Overrides = map[string]catalog.Override{"future": {Context: 123}} },
	} {
		next := q.spec
		change(&next)
		changed, err := New(next, provider.Knobs{}, q.resolver, nil)
		require.NoError(t, err)
		require.NotSame(t, q.cat, changed.cat)
	}
}

func TestCatalogInvalidationDuringFetchCannotPublishOldRows(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		fmt.Fprint(w, `{"data":[{"id":"old"}]}`)
	}))
	defer srv.Close()
	var token atomic.Value
	token.Store("synthetic-a")
	p, err := New(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, ownerResolver{resolve: func() (string, error) { return token.Load().(string), nil }}, nil)
	require.NoError(t, err)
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
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"new"}]}`)
	}))
	defer srv.Close()
	var token atomic.Value
	token.Store("synthetic-a")
	p, err := New(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, ownerResolver{resolve: func() (string, error) { return token.Load().(string), nil }}, nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	token.Store("synthetic-b")
	listed, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	close(release)
	require.Error(t, <-done)
	_, found := p.cat.lookup("new")
	require.True(t, found)
	_, current := p.CatalogAuthority()
	require.True(t, current)
	require.Empty(t, p.CatalogSources())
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
	p, err := New(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, staticToken("synthetic"), nil)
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
	require.Empty(t, p.CatalogWithdrawals())
	sources := p.CatalogSources()
	require.Len(t, sources, 1)
	require.Nil(t, sources[0].ErrorCode)
}
