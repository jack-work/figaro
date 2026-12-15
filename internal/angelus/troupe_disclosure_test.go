package angelus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer"
)

// The troupe handlers judge on the troupe the call names before they look
// anything up, and name this node's troupe only to a caller that may read
// it. A caller without that read cannot confirm a guessed troupe name, tell
// a static troupe from a ledger, or tell someone else's api key from one
// that does not exist.
func TestATroupeHandlerTellsACallerOnlyWhatItsGrantsCover(t *testing.T) {
	public, elsewhere, owner := as("public@kelliher.info"), as("elsewhere"), as("0")
	refusals := []struct {
		name   string
		caller context.Context
		method string
		req    map[string]any
		says   string
	}{
		{"identity for a guessed troupe", public, rpc.MethodTroupeIdentity, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not join on troupe:x"},
		{"identity for the right troupe", public, rpc.MethodTroupeIdentity, map[string]any{"troupe": "estate"}, "user:public@kelliher.info may not join on troupe:estate"},
		{"sign into a guessed troupe", public, rpc.MethodTroupeSign, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not join on troupe:x"},
		{"entries for a guessed troupe", public, rpc.MethodTroupeEntries, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not admin on troupe:x"},
		{"leave a guessed troupe", public, rpc.MethodTroupeLeave, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not admin on troupe:x"},
		{"set a guessed troupe's policy", public, rpc.MethodTroupePolicySet, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not admin on troupe:x"},
		{"mint in a guessed troupe", public, rpc.MethodTroupeAPIKeyMint, map[string]any{"troupe": "x"}, "user:public@kelliher.info may not admin on troupe:x"},
		{"identity, granted on another troupe", elsewhere, rpc.MethodTroupeIdentity, map[string]any{"troupe": "x"}, `this node is not in troupe "x"`},
		{"sign, granted on another troupe", elsewhere, rpc.MethodTroupeSign, map[string]any{"troupe": "x"}, `this node is not in troupe "x"`},
		{"leave, granted on another troupe", elsewhere, rpc.MethodTroupeLeave, map[string]any{"troupe": "x"}, `this node is not in troupe "x"`},
		{"ls, a guessed troupe, for a reader of this one", owner, rpc.MethodTroupeAPIKeyList, map[string]any{"troupe": "x"}, `this node is in troupe estate, not "x"`},
	}
	r := newKeyRig(t, true)
	for _, row := range refusals {
		_, err := r.do(row.caller, row.method, row.req)
		if err == nil || !strings.Contains(err.Error(), row.says) {
			t.Errorf("%s: %v, want %q", row.name, err, row.says)
			continue
		}
		if !strings.Contains(row.says, "estate") && strings.Contains(err.Error(), "estate") {
			t.Errorf("%s: names this node's troupe: %v", row.name, err)
		}
		if strings.Contains(err.Error(), "holds ") {
			t.Errorf("%s: names a role: %v", row.name, err)
		}
	}

	_, k, err := r.mint(owner, "service:ci@troupe:estate", time.Hour)
	require.NoError(t, err)
	for _, caller := range []context.Context{public, elsewhere, as("reader")} {
		_, held := r.do(caller, rpc.MethodTroupeAPIKeyRevoke, map[string]any{"troupe": "estate", "id": k.ID})
		_, missing := r.do(caller, rpc.MethodTroupeAPIKeyRevoke, map[string]any{"troupe": "estate", "id": "aaaaaaaaaa"})
		require.Error(t, held)
		require.Error(t, missing)
		require.Equal(t, strings.ReplaceAll(missing.Error(), "aaaaaaaaaa", k.ID), held.Error(), "someone else's key answers unlike a missing one")
	}

	static, _ := peer.NewStatic(0, nil, nil)
	copied := *r.signRig
	staticRig := &keyRig{signRig: &copied}
	staticRig.a = &Angelus{Registry: r.a.Registry, Backend: r.a.Backend, Policies: r.a.Policies, Troupe: r.a.Troupe, Peers: static}
	staticRig.hs = NewHandlers(ServerConfig{Angelus: staticRig.a, Config: &config.Loaded{}, Ctx: context.Background()})
	lists := []struct {
		name   string
		rig    *keyRig
		caller context.Context
		troupe string
		want   string
	}{
		{"a guessed name, ledger", r, public, "x", "x"},
		{"the right name, ledger", r, public, "estate", "estate"},
		{"no name, ledger", r, public, "", ""},
		{"a guessed name, static", staticRig, public, "x", "x"},
		{"the right name, static", staticRig, public, "estate", "estate"},
		{"no name, static", staticRig, public, "", ""},
		{"no name, ledger, a reader", r, owner, "", "estate"},
	}
	for _, row := range lists {
		out, err := row.rig.do(row.caller, rpc.MethodTroupeAPIKeyList, rpc.TroupeAPIKeyListRequest{Troupe: row.troupe})
		if err != nil {
			t.Errorf("ls, %s: %v", row.name, err)
			continue
		}
		got := out.(rpc.TroupeAPIKeyListResponse)
		if got.Troupe != row.want {
			t.Errorf("ls, %s: troupe %q, want %q", row.name, got.Troupe, row.want)
		}
		if row.caller == public && len(got.Keys) != 0 {
			t.Errorf("ls, %s: listed %d keys", row.name, len(got.Keys))
		}
	}
}
