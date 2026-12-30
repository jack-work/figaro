package boot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/config"
)

type heldToken string

func (h heldToken) TryResolve() (string, bool, error) { return string(h), h != "", nil }
func (heldToken) Invalidate(string) error             { return nil }

// A stored sign-in was found by the provider's name alone, so a provider file
// of that name could have it sent anywhere.
func TestASignInGoesOnlyToTheAddressItWasGivenFor(t *testing.T) {
	cfg, bound := t.TempDir(), filepath.Join(t.TempDir(), "addresses")
	loaded := &config.Loaded{ConfigDir: cfg}
	names := func(base string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(loaded.ProviderAuthPath("house")), 0o700))
		body := ""
		if base != "" {
			body = "base_url = \"" + base + "\"\n"
		}
		require.NoError(t, os.WriteFile(loaded.ProviderAuthPath("house"), []byte(body), 0o600))
	}
	resolve := func(held heldToken) (string, bool, error) {
		s := addressed(loaded, "house", held)
		s.dir = func() (string, error) { return bound, nil }
		return s.TryResolve()
	}
	names("https://house.example/v1")
	_, ok, err := resolve("")
	require.NoError(t, err)
	require.False(t, ok)
	require.NoDirExists(t, bound, "an address was bound with no sign-in")

	token, ok, err := resolve("t")
	require.NoError(t, err, "a sign-in from before has no address: its first use gives it one")
	require.True(t, ok)
	require.Equal(t, "t", token)

	names("https://HOUSE.example/v2")
	_, ok, err = resolve("t")
	require.NoError(t, err, "another path at the same address")
	require.True(t, ok)

	for _, other := range []string{"http://127.0.0.1:9", "http://house.example/v1", "https://house.example:8443/v1", ""} {
		names(other)
		token, ok, err = resolve("t")
		require.ErrorContains(t, err, "https://house.example", other)
		require.ErrorContains(t, err, "figaro provider login house", other)
		require.False(t, ok)
		require.Empty(t, token, "the token came with the refusal")
	}
	names("https://house.example/v1")
	t.Setenv("HOUSE_BASE_URL", "http://127.0.0.1:9")
	_, _, err = resolve("t")
	require.ErrorContains(t, err, "127.0.0.1:9", "the variable names the address too")

	origin, err := providerOrigin(loaded, "house")
	require.NoError(t, err)
	require.NoError(t, writeSignInAddress(bound, "house", origin, os.Rename))
	_, ok, err = resolve("t")
	require.NoError(t, err, "a new sign-in binds anew")
	require.True(t, ok)
}
