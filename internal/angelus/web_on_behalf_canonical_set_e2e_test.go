package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func rawSet(t *testing.T, aria string, fields ...string) json.RawMessage {
	t.Helper()
	id, err := json.Marshal(aria)
	require.NoError(t, err)
	out := `{"` + rpc.AriaKey + `":` + string(id)
	for _, f := range fields {
		out += "," + f
	}
	return json.RawMessage(out + "}")
}

func patchJSON(t *testing.T, kv map[string]string) string {
	t.Helper()
	b, err := json.Marshal(plainPatch(t, kv))
	require.NoError(t, err)
	return string(b)
}

// Pinning a delegated set to the judged version must not reorder its keys:
// the hub has to read the patch the guard judged.
func TestADelegatedSetCannotFlipWhichPatchTheHubReads(t *testing.T) {
	r := onBehalfEndpoint(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	ttl, err := json.Marshal(ttlPatch())
	require.NoError(t, err)
	safe := patchJSON(t, map[string]string{"duke-title": "web"})
	for name, body := range map[string][]string{
		"patch held, PATCH safe": {`"patch":` + string(ttl), `"PATCH":` + safe},
		"PATCH held, patch safe": {`"PATCH":` + string(ttl), `"patch":` + safe},
		"patch held, pAtCh safe": {`"patch":` + string(ttl), `"pAtCh":` + safe},
	} {
		c.call(rpc.MethodSet, rawSet(t, r.aria, body...))
		require.Nil(t, delegatedFormOf(t, c, r.aria).Snapshot.Lookup("system.ttl"), "%s: the delegated caller wrote the owner-held ttl", name)
	}
}

// encoding/json folds ſ to s, so "if_verſion" decodes as if_version. A folded
// spelling must not outrank the version the guard pinned.
func TestADelegatedSetCannotUnpinItsVersionWithAFoldedKey(t *testing.T) {
	hook := &writeAfterJudging{}
	r := onBehalfEndpointOn(t, func(b store.Backend) store.Backend { hook.Backend = b; return hook }, plainMockOutfit, "")
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	for _, key := range []string{"if_verſion", "IF_VERSION", "If_Version"} {
		hook.land = func() {
			r.ownerSets(t, r.aria, map[string]json.RawMessage{"mantra": json.RawMessage(`"owner ` + key + `"`)})
		}
		hook.armed.Store(true)
		reply := c.call(rpc.MethodSet, rawSet(t, r.aria, `"patch":`+patchJSON(t, map[string]string{"duke-title": key}), `"`+key+`":0`))
		require.NotNil(t, reply.Error, "%s: a set judged at a stale version landed", key)
		require.Contains(t, reply.Error.Message, "moved")
		require.Nil(t, delegatedFormOf(t, c, r.aria).Snapshot.Lookup("duke-title"), key)
	}
}
