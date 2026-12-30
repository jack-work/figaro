package angelus_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

// A figaro without scopes may write everywhere by default. A route is the
// owner's, so that default does not reach a figaro outside its own lineage.
func TestARouteMovesByTheOwnerTheLineageOrAWrittenGrant(t *testing.T) {
	r := newReroutePinsRig(t)
	parent := r.born(nil)
	out, err := r.h[rpc.MethodFork](asOwner(), withAria(t, parent, rpc.ForkRequest{FigaroID: parent}))
	require.NoError(t, err)
	child := out.(rpc.ForkResponse).Alternative
	sibling := r.born(nil)
	granted := r.born(map[string]any{form.ScopesKey: []string{"set:aria:" + child, "read:aria:" + child}})
	keyed := r.born(map[string]any{form.ScopesKey: []string{"set:aria:" + child + "#mantra", "read:aria:" + child}})

	writer := func() string {
		t.Helper()
		out, err := r.h[rpc.MethodFormLog](asOwner(), withAria(t, child, rpc.FormLogRequest{FigaroID: child, Key: []string{"system.model"}, Tail: true, Limit: 1}))
		require.NoError(t, err)
		records := out.(rpc.FormLogResponse).Records
		require.Len(t, records, 1)
		return records[0].By.Aria
	}
	for _, c := range []struct {
		name string
		ctx  context.Context
		by   string
		ok   bool
	}{
		{"a sibling without scopes", toolOf(sibling), sibling, false},
		{"a keyed set", toolOf(keyed), keyed, false},
		{"the child on its own", toolOf(child), child, true},
		{"the parent on its child", toolOf(parent), parent, true},
		{"a written whole set", toolOf(granted), granted, true},
		{"the owner", asOwner(), "", true},
	} {
		before := r.key(child, "system.model")
		raw, _ := json.Marshal(c.name)
		err := r.reroute(c.ctx, child, pinsOf(`{"object":{"Set":{"system.model":`+string(raw)+`}}}`))
		if !c.ok {
			require.Error(t, err, c.name)
			require.Equal(t, before, r.key(child, "system.model"), c.name)
			continue
		}
		require.NoError(t, err, c.name)
		require.Equal(t, string(raw), r.key(child, "system.model"), c.name)
		require.Equal(t, c.by, writer(), "%s: the form log does not say who did it", c.name)
	}
	require.Error(t, r.reroute(toolOf(child), parent, nil), "a child moved its parent's route")
}
