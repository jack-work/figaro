package troupe

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The fixture is a join signed before the rename. Its signed bytes name the address
// under the v1 key; any change to them voids every join in every ledger.
func TestAV1JoinSignedBeforeTheRenameStillVerifies(t *testing.T) {
	raw, err := os.ReadFile("testdata/v1_join.json")
	require.NoError(t, err)
	var fx struct {
		Entry   json.RawMessage `json:"entry"`
		ID      string          `json:"id"`
		Message string          `json:"message"`
		SeedHex string          `json:"seed_hex"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	seed, err := hex.DecodeString(fx.SeedHex)
	require.NoError(t, err)
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)

	e, err := DecodeStored(fx.Entry)
	require.NoError(t, err)
	require.Equal(t, "node-a.example:7443", e.Endpoint)
	require.Equal(t, fx.Message, string(e.message()))
	require.Equal(t, fx.ID, e.ID())
	require.True(t, ed25519.Verify(pub, e.message(), e.Sig))

	again, err := json.Marshal(e)
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(again, &keys))
	require.Equal(t, e.Endpoint, keys["endpoint"])
	require.NotContains(t, keys, v1SignedAddressKey, "the retired key is read from a stored ledger, never written")
	back, err := DecodeStored(again)
	require.NoError(t, err)
	require.Equal(t, e, back)
}

// testdata/v1_joined is what `troupe join` on 0.103 wrote: joined.json with
// a join naming its address under the v1 key, and the troupe root it chains
// to. After the upgrade the node reads it whole and the join verifies.
func TestAJoinedFileWrittenBeforeTheRenameIsReadWhole(t *testing.T) {
	d := Dir("testdata/v1_joined")
	es, err := d.Joined()
	require.NoError(t, err)
	require.Len(t, es, 1)
	require.Equal(t, "node-b.example:7443", es[0].Endpoint)
	der, err := os.ReadFile("testdata/v1_joined/root.der")
	require.NoError(t, err)
	root, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	l := NewLedger("estate", root)
	added, err := l.Merge(es...)
	require.NoError(t, err)
	require.Len(t, added, 1)
	require.Equal(t, "node-b.example:7443", l.View().Members["fedcba9876543210fedcba9876543210"].Endpoint)
}
