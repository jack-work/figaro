package modelcat

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/provider"
)

func TestARestartPublishesMemoryOnlyRowsAsHistorical(t *testing.T) {
	fetched := time.Date(2031, 5, 2, 12, 0, 0, 0, time.UTC)
	listed := &models.Discovery{State: "listed", Source: "chatgpt_native_models", Scope: "account_reported", FetchedAt: &fetched}
	before := New(Config{})
	before.recordSources("native", nil, []provider.ModelInfo{{ID: "future", Entry: models.Entry{Discovery: listed}}},
		[]models.CatalogSource{{Upstream: "native", Source: "chatgpt_native_models", Scope: "account_reported", FetchedAt: &fetched, Complete: true, Persistence: "memory"}},
		false, fetched, nil)
	before.recordSources("disk", nil, []provider.ModelInfo{{ID: "kept", Entry: models.Entry{Discovery: listed}}},
		[]models.CatalogSource{{Upstream: "disk", Source: "chatgpt_native_models", Scope: "account_reported", FetchedAt: &fetched, Complete: true, Persistence: "disk"}},
		false, fetched, nil)
	before.record("generic", nil, []provider.ModelInfo{{ID: "plain"}}, false, fetched, nil)

	after := New(Config{Form: before.Form()})
	all, err := models.Providers(after.Snapshot())
	require.NoError(t, err)

	native := all["native"]
	require.Zero(t, native.RefreshedAt, "a memory-only catalog must be due at once after a restart")
	require.True(t, native.Catalogs[0].Stale)
	row, ok := native.Find("future")
	require.True(t, ok, "historical rows stay visible")
	require.True(t, row.Discovery.Stale, "historical rows are never current-listed")

	disk := all["disk"]
	require.Equal(t, fetched.UnixMilli(), disk.RefreshedAt)
	kept, _ := disk.Find("kept")
	require.False(t, kept.Discovery.Stale)
	require.Equal(t, fetched.UnixMilli(), all["generic"].RefreshedAt)
}
