package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/config"
)

func baseAlone(t *testing.T) *config.Loaded {
	t.Helper()
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	return &config.Loaded{Bases: []string{"/nix/store/x-figaro-base"}, ReadOnly: true}
}

func TestTheWizardRefusesWhenTheConfigIsABaseAlone(t *testing.T) {
	err := runWizard(context.Background(), baseAlone(t), rpc.ErrorData{})
	require.ErrorContains(t, err, "Nix source")
}

func TestAzureLoginRefusesWhenTheConfigIsABaseAlone(t *testing.T) {
	err := runAzureLogin(context.Background(), baseAlone(t), nil)
	require.ErrorContains(t, err, "Nix source")
}

func TestOAuthLoginRefusesABaseOwnedHeaderBeforeItSignsIn(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	base, overlay := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(base, "providers"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "providers", "gw.toml"), []byte("[headers]\nX-Org = \"fleet\"\n"), 0o644))
	loaded, err := config.LoadLayers(overlay, []string{base}, false)
	require.NoError(t, err)
	s := auth.OAuthSettings{Issuer: "https://issuer.invalid", ClientID: "c", ClaimHeaders: map[string][]string{"x-org": {"org"}}}
	err = runOAuthLogin(context.Background(), loaded, "gw", "gw", s, "", nil)
	var owned *config.BaseOwnedError
	require.ErrorAs(t, err, &owned)
}

func TestTroupeJoinRefusesATroupeTableABaseSets(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	base, overlay := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(base, "config.toml"), []byte("[endpoint.tls]\nlisten = \"0.0.0.0:7443\"\n"), 0o644))
	loaded, err := config.LoadLayers(overlay, []string{base}, false)
	require.NoError(t, err)
	err = refuseTroupeConfigWrite(loaded, "join")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), filepath.Join(base, "config.toml")), err.Error())
}

func TestTroupeLoginIsNotRefusedForTablesItNeverWrites(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	base, overlay := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(base, "config.toml"), []byte("[endpoint.tls]\nlisten = \"0.0.0.0:7443\"\n[troupe]\nname = \"estate\"\n"), 0o644))
	loaded, err := config.LoadLayers(overlay, []string{base}, false)
	require.NoError(t, err)
	require.NoError(t, refuseTroupeConfigWrite(loaded, "login"))
}
