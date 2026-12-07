package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/keyconf"
)

func linkReadOnly(t *testing.T, store, name, body, at string) {
	t.Helper()
	src := filepath.Join(store, name)
	require.NoError(t, os.WriteFile(src, []byte(body), 0o444))
	require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o700))
	require.NoError(t, os.Symlink(src, at))
}

func requireLinkIntact(t *testing.T, at, store, name, body string) {
	t.Helper()
	target, err := os.Readlink(at)
	require.NoError(t, err, "the link was replaced")
	require.Equal(t, filepath.Join(store, name), target)
	data, err := os.ReadFile(filepath.Join(store, name))
	require.NoError(t, err)
	require.Equal(t, body, string(data))
}

func TestWritersRefuseAStoreLinkedOverlayFileWithoutABaseAndLeaveTheLink(t *testing.T) {
	t.Setenv(config.BaseEnv, "")
	store, overlay := t.TempDir(), t.TempDir()
	keys := "[bind.leader]\nw = \"status-pit\"\n"
	provider := "base_url = \"https://example.test\"\n"
	linkReadOnly(t, store, "keys.toml", keys, filepath.Join(overlay, "keys.toml"))
	linkReadOnly(t, store, "azure.toml", provider, filepath.Join(overlay, "providers", "azure.toml"))
	require.NoError(t, os.Chmod(store, 0o555))
	t.Cleanup(func() { _ = os.Chmod(store, 0o755) })
	loaded, err := config.Load(overlay)
	require.NoError(t, err)

	for _, err := range []error{
		keysEdit(loaded, func(f *keyconf.File) error { f.Set("leader", "q", "queue-pit"); return nil }),
		mergeProviderFile(loaded, "azure", map[string]string{"base_url": "https://other.test"}),
	} {
		require.Error(t, err)
		require.Contains(t, err.Error(), "change it at its source")
		require.False(t, strings.Contains(err.Error(), "base"), err.Error())
	}
	requireLinkIntact(t, filepath.Join(overlay, "keys.toml"), store, "keys.toml", keys)
	requireLinkIntact(t, filepath.Join(overlay, "providers", "azure.toml"), store, "azure.toml", provider)
}

func TestKeysEditWritesThroughALinkToAWritableFileAndKeepsTheLink(t *testing.T) {
	t.Setenv(config.BaseEnv, "")
	target := filepath.Join(t.TempDir(), "dotfiles", "keys.toml")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
	require.NoError(t, os.WriteFile(target, []byte("[bind.leader]\nw = \"status-pit\"\n"), 0o600))
	overlay := t.TempDir()
	link := filepath.Join(overlay, "keys.toml")
	require.NoError(t, os.Symlink(target, link))
	loaded, err := config.Load(overlay)
	require.NoError(t, err)
	require.NoError(t, keysEdit(loaded, func(f *keyconf.File) error { f.Set("leader", "q", "queue-pit"); return nil }))
	got, err := os.Readlink(link)
	require.NoError(t, err)
	require.Equal(t, target, got)
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(data), "queue-pit")
}

func TestASealedKeyIsNotRemovedThroughALinkIntoABase(t *testing.T) {
	base, overlay := t.TempDir(), t.TempDir()
	body := "api_key = \"AGE-ENC[abc]\"\n"
	require.NoError(t, os.MkdirAll(filepath.Join(base, "providers"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "providers", "gw.toml"), []byte(body), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(base, "providers"), filepath.Join(overlay, "providers")))
	loaded := &config.Loaded{ConfigDir: overlay, Bases: []string{base}}
	require.Error(t, removeSealedKey(loaded, loaded.ProviderAuthPath("gw")))
	data, err := os.ReadFile(filepath.Join(base, "providers", "gw.toml"))
	require.NoError(t, err)
	require.Equal(t, body, string(data))
}
