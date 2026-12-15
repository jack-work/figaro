package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The shipped migration turns a config the loader refuses into one it reads,
// a second run changes nothing, and -r restores the file for a rollback.
func TestTheEndpointMigrationRewritesWhatTheLoaderRefuses(t *testing.T) {
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("no perl")
	}
	before, err := os.ReadFile("testdata/migrate_endpoint/before.toml")
	require.NoError(t, err)
	after, err := os.ReadFile("testdata/migrate_endpoint/after.toml")
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(path, before, 0o600))
	_, err = Load(dir)
	require.Error(t, err)

	script, err := filepath.Abs("../../scripts/migrate-endpoint-config.pl")
	require.NoError(t, err)
	for range 2 {
		cmd := exec.Command(perl, script, path)
		cmd.Env = []string{"HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, string(after), string(got))
	}
	_, err = Load(dir)
	require.NoError(t, err)

	cmd := exec.Command(perl, script, "-r", path)
	cmd.Env = []string{"HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(before), string(got))
}
