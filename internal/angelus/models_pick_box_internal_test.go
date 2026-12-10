package angelus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/config"
)

const boxListsConfig = `[sandbox.boxes.allows-mock]
exec = "/nonexistent/a.sock"
providers = ["mock"]
[sandbox.boxes.allows-any]
exec = "/nonexistent/b.sock"
providers = ["*"]
[sandbox.boxes.unlisted]
exec = "/nonexistent/c.sock"
`

var boxListsFixture = []struct {
	name     string
	settings bool
	box      string
	provider string
	listed   bool
}{
	{name: "no settings loaded", box: "allows-any", provider: "mock"},
	{name: "box lists the provider", settings: true, box: "allows-mock", provider: "mock", listed: true},
	{name: "box lists another provider", settings: true, box: "allows-mock", provider: "other"},
	{name: "box lists every provider", settings: true, box: "allows-any", provider: "other", listed: true},
	{name: "box lists no providers", settings: true, box: "unlisted", provider: "mock"},
	{name: "box not declared", settings: true, box: "undeclared", provider: "mock"},
}

func TestABoxListsAProviderOnlyByItsDeclaredProviders(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(boxListsConfig), 0o600))
	loaded, err := config.Load(dir)
	require.NoError(t, err)
	for _, row := range boxListsFixture {
		h := &handlers{angelus: &Angelus{}}
		if row.settings {
			h.config = loaded
		}
		require.Equal(t, row.listed, h.boxListsProvider(row.box, row.provider), row.name)
	}
}
