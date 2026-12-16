package routed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/provider"
)

func TestAnUnsupportedModelIsRefusedOnAColdCacheWithoutDispatch(t *testing.T) {
	var listings, dispatches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			dispatches.Add(1)
			http.Error(w, "unexpected dispatch", http.StatusTeapot)
			return
		}
		listings.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"seat/realtime","supported_endpoints":["/responses"],"rou2_adapter":{"state":"unsupported","reasons":["unsupported_protocol"],"protocol":"realtime","evidence":[]}}]}`)
	}))
	defer srv.Close()
	p, err := newTested(Spec{Name: t.Name(), BaseURL: func() string { return srv.URL }, Catalog: "/models", Mapping: catalog.Mapping{List: "data", Endpoints: []string{"supported_endpoints"}}}, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	require.True(t, p.cat.empty())
	_, err = p.route(context.Background(), "seat/realtime")
	require.ErrorContains(t, err, "subscription_adapter_unsupported")
	require.Equal(t, int32(1), listings.Load())
	require.Zero(t, dispatches.Load())
}
