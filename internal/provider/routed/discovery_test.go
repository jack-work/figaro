package routed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryKeepsUnroutableAndUnsupportedRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"unknown"},{"id":"unsupported","rou2_adapter":{"state":"unsupported","reasons":["unsupported_protocol"],"protocol":"realtime","evidence":[]}}]}`)
	}))
	defer srv.Close()
	p := mustNew(t, Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}})
	listed, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 2)
	require.Empty(t, p.cachedRoute("unknown"))
	_, err = p.route(context.Background(), "unsupported")
	require.ErrorContains(t, err, "subscription_adapter_unsupported")
}

func TestCatalog304PreservesContentFetchTime(t *testing.T) {
	c := newCatalogCache(nil)
	at := time.Unix(100, 0)
	c.store(map[string]models.Entry{"x": {}}, []catalog.Model{{ID: "x"}}, "v1", at)
	_, ok := c.revalidated("v1", at.Add(time.Hour))
	require.True(t, ok)
	require.True(t, at.Equal(c.fetchedAt()))
	require.True(t, at.Add(time.Hour).Equal(c.validatedAt()))
	_, ok = c.revalidated("wrong", at.Add(2*time.Hour))
	require.False(t, ok)
	_, ok = newCatalogCache(nil).revalidated("v1", at)
	require.False(t, ok)
}

func TestFailedCatalogDoesNotReplaceLastGood(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprint(w, `{"data":[{"id":"old"}]}`)
		} else {
			fmt.Fprint(w, `{"data":[{"id":"seed-must-not-parse"}]}`)
		}
	}))
	defer srv.Close()
	p := mustNew(t, Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}})
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	at := p.cat.fetchedAt()
	status = http.StatusServiceUnavailable
	_, err = p.Models(context.Background())
	require.ErrorContains(t, err, "503")
	require.True(t, at.Equal(p.cat.fetchedAt()))
	_, old := p.cat.lookup("old")
	require.True(t, old)
	_, seed := p.cat.lookup("seed-must-not-parse")
	require.False(t, seed)
}
