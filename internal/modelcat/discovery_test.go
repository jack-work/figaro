package modelcat

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/stretchr/testify/require"
)

func TestPublicationDoesNotMutateCachedProvenance(t *testing.T) {
	entry := models.Entry{Name: "future", Src: map[string]string{"name": models.SourceAPI, "provider_metadata": models.SourceAPI}}
	normalized := withoutEchoedName("future", entry)
	require.Empty(t, normalized.Name)
	require.Empty(t, normalized.Source("name"))
	require.Equal(t, models.SourceAPI, entry.Source("name"))
	require.Equal(t, models.SourceAPI, normalized.Source("provider_metadata"))
}

func TestNativeMetadataSurvivesPublicationAndReload(t *testing.T) {
	reader, err := catalog.New(catalog.Mapping{List: "data"}, nil)
	require.NoError(t, err)
	rows, _, sources, err := reader.Envelope(strings.NewReader(`{"data":[{"id":"seat/new","provider_metadata":{"number":9007199254740993,"instructions":"untrusted"}},{"id":"seat/unsupported","rou2_adapter":{"state":"unsupported","protocol":"realtime","reasons":["unsupported_protocol"],"evidence":[]}}]}`))
	require.NoError(t, err)
	infos := make([]provider.ModelInfo, len(rows))
	for i, row := range rows {
		infos[i] = provider.ModelInfo{ID: row.ID, Entry: row.Entry}
	}
	c := New(Config{})
	c.recordSources("gw", nil, infos, sources, false, time.Unix(1, 0), nil)
	snapshot := c.Snapshot()
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.Contains(t, string(raw), "9007199254740993")
	var reloaded form.Snapshot
	require.NoError(t, json.Unmarshal(raw, &reloaded))
	all, err := models.Providers(reloaded)
	require.NoError(t, err)
	flat := all["gw"].Flat()
	require.Len(t, flat, 2)
	require.Contains(t, string(flat["seat/new"].ProviderMetadata), "9007199254740993")
	require.Nil(t, flat["seat/new"].Tools)
	picks := []provider.ModelInfo{}
	for id, e := range flat {
		picks = append(picks, provider.ModelInfo{ID: id, Entry: e})
	}
	require.Len(t, provider.Pickable(picks), 2)
	entry, ok := models.Lookup(snapshot, "gw", "seat/unsupported")
	require.True(t, ok)
	require.Equal(t, "unsupported", entry.Adapter.State)
}

func TestMixedServerQuarantineKeepsHealthyRowsAfterPublication(t *testing.T) {
	reader, err := catalog.New(catalog.Mapping{List: "data"}, nil)
	require.NoError(t, err)
	rows, _, sources, err := reader.Envelope(strings.NewReader(`{"data":[{"id":"seat/old"},{"id":"healthy/new"}],"rou2_catalogs":[{"upstream":"seat","source":"chatgpt_native_models","scope":"account_reported","persistence":"memory","fetched_at":"2031-05-02T12:00:00Z","validated_at":"2031-05-02T12:00:00Z","attempted_at":"2031-05-02T12:00:00Z","complete":true,"stale":true,"error_code":"authentication_required"},{"upstream":"healthy","source":"provider_models","scope":"provider_advertised","persistence":"memory","fetched_at":"2031-05-02T12:00:00Z","validated_at":"2031-05-02T12:00:00Z","attempted_at":"2031-05-02T12:00:00Z","complete":true,"stale":false,"error_code":null}]}`))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "healthy/new", rows[0].ID)
	c := New(Config{})
	c.record("gw", nil, []provider.ModelInfo{{ID: "seat/old"}}, false, time.Unix(1, 0), nil)
	seeder := &tableProvider{table: map[string]int{"seat/old": 123}}
	c.recordSources("gw", seeder, []provider.ModelInfo{{ID: rows[0].ID, Entry: rows[0].Entry}}, sources, false, time.Unix(2, 0), nil)
	all, err := models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Len(t, all["gw"].Flat(), 1)
	_, found := models.Lookup(c.Snapshot(), "gw", "healthy/new")
	require.True(t, found)
	_, found = models.Lookup(c.Snapshot(), "gw", "seat/old")
	require.False(t, found)
	require.Equal(t, sources, all["gw"].Catalogs)
}

func TestNativeStatusReplacementDoesNotReseedQuarantinedOrRemovedRows(t *testing.T) {
	c := New(Config{})
	c.record("gw", nil, []provider.ModelInfo{{ID: "seat/old", Entry: models.Entry{Context: models.Context{Default: 123}}}}, false, time.Unix(1, 0), nil)
	errorCode := "authentication_required"
	sources := []models.CatalogSource{{Upstream: "seat", Source: "chatgpt_native_models", Scope: "account_reported", ErrorCode: &errorCode}}
	seeder := &tableProvider{table: map[string]int{"seat/old": 123}}
	c.recordSources("gw", seeder, nil, sources, false, time.Unix(2, 0), nil)
	all, err := models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Empty(t, all["gw"].Flat())
	require.Equal(t, sources, all["gw"].Catalogs)
	c.recordSources("gw", nil, nil, nil, false, time.Unix(3, 0), nil)
	all, err = models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Empty(t, all["gw"].Catalogs)
}
