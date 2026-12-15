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
	dry := exec.Command(perl, script, "-n", path)
	dry.Env = []string{"HOME=" + t.TempDir()}
	out, err := dry.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "6 rewrites (dry run, nothing written)")
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(before), string(unchanged), "a dry run wrote the file")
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
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(before), string(got))
}

// Shapes the rewrite does not map are named and fail the run; a key the
// rollback never wrote is left alone and not reported.
func TestTheEndpointMigrationNamesWhatItCannotRewrite(t *testing.T) {
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("no perl")
	}
	script, err := filepath.Abs("../../scripts/migrate-endpoint-config.pl")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body string
		back, ok   bool
		report     string
	}{
		{"an inline box table", "[sandbox.boxes]\njudge = { exec = \"/run/b/x.sock\", door = \"/run/b/e.sock\" }\n", false, false, "judge = {"},
		{"a dotted key under the boxes table", "[sandbox.boxes]\njudge.door = \"/run/b/e.sock\"\n", false, false, "judge.door"},
		{"a quoted dotted box name", "sandbox.boxes.\"my box\".door = \"/run/b/e.sock\"\n", false, false, "\"my box\".door"},
		{"a static peer on rollback", "[peers.spain]\nendpoint = \"tls://spain.lan:7443\"\n[endpoint.web]\npath = \"/x.sock\"\n", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			args := []string{script, path}
			if tc.back {
				args = []string{script, "-r", path}
			}
			cmd := exec.Command(perl, args...)
			cmd.Env = []string{"HOME=" + t.TempDir()}
			out, err := cmd.CombinedOutput()
			if tc.ok {
				require.NoError(t, err, "%s", out)
				require.NotContains(t, string(out), "edit by hand")
			} else {
				require.Error(t, err, "%s", out)
				require.Contains(t, string(out), tc.report)
			}
			if tc.back {
				got, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Contains(t, string(got), "[peers.spain]\nendpoint = ")
				require.Contains(t, string(got), "[door.web]")
			}
		})
	}
}
