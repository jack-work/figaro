package outfit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/outfit"
)

func writeAt(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func TestAFileNameReadsTheHighestLayerHoldingIt(t *testing.T) {
	base, overlay := t.TempDir(), t.TempDir()
	writeAt(t, filepath.Join(base, "credo.md"), "base credo")
	writeAt(t, filepath.Join(base, "outfits", "seat.toml"), "system = { credo = { fileName = \"credo.md\" } }\n")
	o := outfit.New(overlay)
	o.SetRoots(rootsOf(base, overlay))
	o.SetAssetLayers([]string{base, overlay})

	patch, err := o.Load("seat")
	require.NoError(t, err)
	var env outfit.ContentEnvelope
	require.NoError(t, json.Unmarshal(mustEntry(patch, "system.credo"), &env))
	assert.Equal(t, "base credo", env.Content)

	writeAt(t, filepath.Join(overlay, "credo.md"), "overlay credo")
	o.Reload()
	patch, err = o.Load("seat")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(mustEntry(patch, "system.credo"), &env))
	assert.Equal(t, "overlay credo", env.Content)
}

func TestADirNameMergesEveryLayerByNameAndTheHigherWins(t *testing.T) {
	base, overlay := t.TempDir(), t.TempDir()
	writeAt(t, filepath.Join(base, "skills", "a.md"), "base a")
	writeAt(t, filepath.Join(base, "skills", "b.md"), "base b")
	writeAt(t, filepath.Join(overlay, "skills", "b.md"), "overlay b")
	writeAt(t, filepath.Join(base, "outfits", "seat.toml"), "skills = { dirName = \"skills\" }\n")
	o := outfit.New(overlay)
	o.SetRoots(rootsOf(base, overlay))
	o.SetAssetLayers([]string{base, overlay})

	patch, err := o.Load("seat")
	require.NoError(t, err)
	for key, want := range map[string]string{"skills.a": "base a", "skills.b": "overlay b"} {
		var env outfit.ContentEnvelope
		require.NoError(t, json.Unmarshal(mustEntry(patch, key), &env))
		assert.Equal(t, want, env.Content, key)
	}
}

func rootsOf(base, overlay string) config.OutfitRoots {
	return config.OutfitRoots{Dirs: []config.OutfitRoot{
		{Path: filepath.Join(base, "outfits"), Managed: true},
		{Path: filepath.Join(overlay, "outfits")},
	}}
}
