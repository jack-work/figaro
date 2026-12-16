package routed

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/catalogmaps"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider"
)

func TestGenericCatalogPublishesAsAtTheBase(t *testing.T) {
	var gets atomic.Int32
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if s := status.Load(); s != 200 {
			http.Error(w, "synthetic refusal body", int(s))
			return
		}
		fmt.Fprint(w, `{"data":[
			{"id":"plain","name":"Plain","context_length":128000,"max_output_tokens":4096,"supported_endpoints":["/chat/completions"]},
			{"id":"vendor/routed","context_window":200000,"supports_tools":true,"capabilities":{"image_input":{"supported":false}}},
			{"id":"picker","model_picker_enabled":false,"supported_parameters":["tools","reasoning"],"future_field":{"n":9007199254740993}},
			{"id":"plain","name":"Plain duplicate","context_length":64000}
		]} {"trailing":true}`)
	}))
	defer srv.Close()
	at := time.Unix(1_900_000_000, 0)
	spec := Spec{Name: "golden-generic", BaseURL: func() string { return srv.URL }, Catalog: "/models", Default: Chat, Mapping: catalogmaps.Builtin("generic")}
	builds := 0
	c := modelcat.New(modelcat.Config{Now: func() time.Time { return at }, Build: func(string) (provider.Provider, error) {
		builds++
		return newTested(spec, provider.Knobs{}, staticToken(fmt.Sprintf("rotating-%d", builds)), nil)
	}})
	require.NoError(t, c.Refresh(context.Background(), spec.Name))
	other, err := newTested(spec, provider.Knobs{}, staticToken("another-figaro"), nil)
	require.NoError(t, err)
	transport, err := other.route(context.Background(), "vendor/routed")
	require.NoError(t, err)
	listed := snapshotJSON(t, c)
	status.Store(401)
	at = at.Add(time.Hour)
	require.NoError(t, c.Refresh(context.Background(), spec.Name))
	refused := snapshotJSON(t, c)

	got, err := json.MarshalIndent(map[string]any{"listed": listed, "after_401": refused, "gets": gets.Load(), "other_figaro_route": transport}, "", " ")
	require.NoError(t, err)
	const golden = "testdata/generic-models.golden.json"
	if os.Getenv("FIGARO_UPDATE_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(golden, append(got, '\n'), 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
}

func snapshotJSON(t *testing.T, c *modelcat.Catalog) map[string]any {
	t.Helper()
	raw, err := json.Marshal(c.Snapshot())
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	if p, ok := out["golden-generic"].(map[string]any); ok {
		if e, ok := p["error"].(string); ok && e != "" {
			p["error"] = "present"
		}
	}
	return out
}
