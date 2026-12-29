package angelus_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func TestADelegateReadsTheKeysItsWritesAreRefusedFor(t *testing.T) {
	r := onBehalfEndpoint(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	reply := c.call(rpc.MethodForm, onAria(r.aria, nil))
	require.Nil(t, reply.Error)
	var read rpc.FormResponse
	require.NoError(t, json.Unmarshal(reply.Result, &read))
	require.True(t, read.Access.Writable())

	paths := []string{"title", "notes.today", "name", "name.x", "role-name", "aria_id", "worker.pool", "worker.pool.size", "worker.other", "system", "system.added_tomorrow", "runtime"}
	for _, k := range form.WellKnownKeys() {
		key := strings.ReplaceAll(k.Key, "<id>", "a1")
		paths = append(paths, key, key+".child")
	}
	for _, path := range paths {
		d, denied := read.Access.Refusal(path)
		why := authz.DelegatedKeyRefusal(path, nil)
		require.Equal(t, why != "", denied, "%s: the guard says %q, access %q", path, why, d.Reason)
	}
	require.Empty(t, authz.DelegatedKeyRefusal("title", nil))

	owned, err := r.owner.Create(r.ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	var byOwner rpc.FormResponse
	require.NoError(t, dialAria(t, r.daemon, owned.FigaroID, nil).Call(r.ctx, rpc.MethodForm, rpc.FormRequest{}, &byOwner))
	for _, d := range byOwner.Access.Deny {
		require.NotEqual(t, rpc.DenyDelegated, d.Kind, "a caller who acts for nobody is told of %s", d.Key)
	}

	reply = c.call(rpc.MethodSet, onAria(r.aria, map[string]any{"patch": plainPatch(t, map[string]string{"name": "mine"})}))
	require.NotNil(t, reply.Error)
	d, denied := read.Access.Refusal("name")
	require.True(t, denied)
	require.Contains(t, reply.Error.Message, "name "+d.Reason)
}
