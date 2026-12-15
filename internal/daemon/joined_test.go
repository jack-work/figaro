package daemon

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/troupe"
)

// The join file a 0.103 `troupe join` wrote is taken into the ledger at
// start and only then removed; a join the ledger refuses stays on disk,
// rewritten under the new key, for the next start.
func TestAJoinFileIsKeptUntilTheLedgerTakesIt(t *testing.T) {
	der, err := os.ReadFile("../troupe/testdata/v1_joined/root.der")
	require.NoError(t, err)
	root, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	other, err := troupe.RootCert("estate", otherKey)
	require.NoError(t, err)
	old, err := os.ReadFile("../troupe/testdata/v1_joined/joined.json")
	require.NoError(t, err)

	for _, tc := range []struct {
		name  string
		root  *x509.Certificate
		taken bool
	}{
		{"the troupe's root", root, true},
		{"another root", other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := troupe.Dir(t.TempDir())
			require.NoError(t, os.WriteFile(filepath.Join(string(d), "joined.json"), old, 0o600))
			joined, err := d.Joined()
			require.NoError(t, err)
			m := peer.NewLedger("self", troupe.NewLedger("estate", tc.root), &peer.Credentials{})
			takeJoined(d, m, joined)
			_, member := m.View().Members["fedcba9876543210fedcba9876543210"]
			require.Equal(t, tc.taken, member)
			after, err := os.ReadFile(d.JoinedPath())
			if tc.taken {
				require.ErrorIs(t, err, os.ErrNotExist)
				return
			}
			require.NoError(t, err, "a refused join was deleted")
			require.Contains(t, string(after), `"endpoint":"node-b.example:7443"`)
			again, err := d.Joined()
			require.NoError(t, err)
			require.Equal(t, joined[0].ID(), again[0].ID())
		})
	}
}
