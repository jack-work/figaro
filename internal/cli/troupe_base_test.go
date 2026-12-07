package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/config"
)

func newLayeredJoinRig(t *testing.T, base, overlay string) (*joinRig, string) {
	t.Helper()
	b, o := t.TempDir(), t.TempDir()
	if base != "" {
		require.NoError(t, os.WriteFile(filepath.Join(b, "config.toml"), []byte(base), 0o644))
	}
	if overlay != "" {
		require.NoError(t, os.WriteFile(filepath.Join(o, "config.toml"), []byte(overlay), 0o600))
	}
	loaded, err := config.LoadLayers(o, []string{b}, false)
	require.NoError(t, err)
	return &joinRig{site: joinSite{loaded: loaded, stateDir: t.TempDir(), node: "node-b"}, out: &bytes.Buffer{}}, b
}

func TestTroupeLeaveRefusesATroupeABaseDeclaresBeforeItSignsAnything(t *testing.T) {
	r, base := newLayeredJoinRig(t, memberConfig, "")
	f := &fakeLeave{}
	err := troupeLeave(context.Background(), f, r.site, "estate", r.opts(joinOpts{Yes: true}))
	require.ErrorContains(t, err, filepath.Join(base, "config.toml"))
	require.Zero(t, f.asked, "the leave was signed before the refusal")
}

func TestTroupeLeaveTakesWhatTheOverlayHoldsWhenTheBaseHoldsNone(t *testing.T) {
	r, _ := newLayeredJoinRig(t, "default_outfit = \"mock\"\n", "# mine\n"+memberConfig)
	f := &fakeLeave{}
	require.NoError(t, troupeLeave(context.Background(), f, r.site, "estate", r.opts(joinOpts{Yes: true})))
	data, err := os.ReadFile(r.site.loaded.ConfigPath)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(data), "# mine\n"), "the leave dropped the overlay's comment:\n%s", data)
	require.NotContains(t, string(data), "[troupe]")
}

func TestADelegationRefusesToChangeABasePolicyPath(t *testing.T) {
	r, base := newLayeredJoinRig(t, "[authz]\npolicy = \"policy.toml\"\n", "")
	basePolicy := "[roles.reader]\npermissions = [\"read:*\"]\n"
	require.NoError(t, os.WriteFile(filepath.Join(base, "policy.toml"), []byte(basePolicy), 0o644))
	err := writeDelegation(r.out, r.site.loaded, "estate", delegateAll, "user:1000")
	require.ErrorContains(t, err, filepath.Join(base, "config.toml"))
	data, err := os.ReadFile(filepath.Join(base, "policy.toml"))
	require.NoError(t, err)
	require.Equal(t, basePolicy, string(data))
}

func TestADelegationOverABasePolicyCopiesItUpAndDoctorNamesTheShadow(t *testing.T) {
	b, o := t.TempDir(), t.TempDir()
	basePolicy := "[roles.reader]\npermissions = [\"read:*\"]\n"
	require.NoError(t, os.WriteFile(filepath.Join(b, "policy.toml"), []byte(basePolicy), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(o, "config.toml"), []byte(fmt.Sprintf("[authz]\npolicy = %q\n", filepath.Join(b, "policy.toml"))), 0o600))
	loaded, err := config.LoadLayers(o, []string{b}, false)
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, writeDelegation(&out, loaded, "estate", delegateAll, "user:1000"))

	after, err := os.ReadFile(filepath.Join(b, "policy.toml"))
	require.NoError(t, err)
	require.Equal(t, basePolicy, string(after), "the delegation wrote into the base")
	up, err := os.ReadFile(filepath.Join(o, "policy.toml"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(up), basePolicy), "the copy lost the base's grants:\n%s", up)

	reloaded, err := loaded.Reload()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(o, "policy.toml"), reloaded.PolicyPath())
	var shadow *config.Shadow
	for _, s := range reloaded.Shadows() {
		if s.Name == "policy.toml" {
			s := s
			shadow = &s
		}
	}
	require.NotNil(t, shadow, "doctor does not name the copied-up policy")
	require.Equal(t, filepath.Join(o, "policy.toml"), shadow.Wins)
	require.Equal(t, []string{filepath.Join(b, "policy.toml")}, shadow.Hidden)
}
