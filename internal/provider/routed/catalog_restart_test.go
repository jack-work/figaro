package routed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider"
)

func TestARestartedGenericOwnerKeepsPersistedRowsThroughAFailedFirstRefresh(t *testing.T) {
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"generic","supported_endpoints":["/chat/completions"]}]}`)
	}))
	defer srv.Close()
	spec := Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Default: Chat, Mapping: catalog.Mapping{List: "data"}}
	build := func() provider.Provider {
		p, err := newTested(spec, provider.Knobs{}, staticToken("synthetic"), nil)
		require.NoError(t, err)
		return p
	}
	first := build()
	at := time.Unix(1_900_000_000, 0)
	before := modelcat.New(modelcat.Config{Build: func(string) (provider.Provider, error) { return first, nil }, Now: func() time.Time { return at }})
	require.NoError(t, before.Refresh(context.Background(), spec.Name))
	_, found := models.Lookup(before.Snapshot(), spec.Name, "generic")
	require.True(t, found)

	down.Store(true)
	restarted := build()
	after := modelcat.New(modelcat.Config{Form: before.Form(), Build: func(string) (provider.Provider, error) { return restarted, nil }, Now: func() time.Time { return at.Add(time.Minute) }})
	require.NoError(t, after.Refresh(context.Background(), spec.Name))
	_, found = models.Lookup(after.Snapshot(), spec.Name, "generic")
	require.True(t, found, "a fresh generic owner is unvalidated, not rejected")
	status, _ := models.ProviderStatus(after.Snapshot(), spec.Name)
	require.Contains(t, status.Error, "502")
	require.Equal(t, at.UnixMilli(), status.RefreshedAt.UnixMilli())
}
