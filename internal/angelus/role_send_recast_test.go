package angelus

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
	"github.com/jack-work/jkrpc"
)

// A seat recast between the daemon resolving it and the guard judging the
// send leaves the guard refusing the old holder; the refusal names only the
// seat the caller sent to.
func TestASeatRecastMidSendIsRefusedWithoutNamingEitherHolder(t *testing.T) {
	a := &Angelus{Registry: NewRegistry(), Backend: store.NewTestBackend(t), Hubs: newHubs()}
	pre := &handlers{angelus: a}
	holder, next := mintConversation(t, pre), mintConversation(t, pre)
	target := func(id string) form.Patch {
		raw, _ := json.Marshal(id)
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": raw}, nil)
	}
	role, _, err := a.Backend.CreateForm("", target(holder))
	if err != nil {
		t.Fatal(err)
	}
	a.Policies = authz.NewPolicies(jkauthz.Principal{Kind: jkauthz.KindUser, ID: "owner"}, StoreFacts(a.Backend))
	policy := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(policy, []byte("[roles.sender]\npermissions = [\"send:role:"+role+"\"]\n[[bind]]\nrole = \"sender\"\nprincipals = [\"user:sender\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Policies.Reload(policy); err != nil {
		t.Fatal(err)
	}
	hs := NewHandlers(ServerConfig{Angelus: a, Config: &config.Loaded{}, Ctx: inProcess(context.Background())})
	guard := authz.Guard(map[string]jkrpc.HandlerFunc{rpc.MethodQua: func(context.Context, json.RawMessage) (any, error) {
		return rpc.QuaResponse{OK: true}, nil
	}}, authz.AriaHeader{}, hs.h.policy())[rpc.MethodQua]
	sender := authz.WithPrincipal(inProcess(context.Background()), rpc.Principal{Kind: rpc.PrincipalUser, ID: "sender"})
	raw, _ := json.Marshal(rpc.QuaRequest{Text: "report"})
	sent, err := rpc.WithAria(raw, role)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := hs.h.resolvingIDs(rpc.MethodQua, guard)(sender, sent); err != nil {
		t.Fatalf("a send to the seat with no recast: %v", err)
	}
	recastFirst := func(ctx context.Context, params json.RawMessage) (any, error) {
		if _, err := a.Backend.ApplyForm(role, target(next)); err != nil {
			t.Fatal(err)
		}
		return guard(ctx, params)
	}
	_, err = hs.h.resolvingIDs(rpc.MethodQua, recastFirst)(sender, sent)
	if err == nil {
		t.Fatal("the guard let a send through to a holder the seat no longer names")
	}
	if strings.Contains(err.Error(), holder) || strings.Contains(err.Error(), next) || !strings.Contains(err.Error(), role) {
		t.Fatalf("the refusal names a holder, or not the seat: %v", err)
	}
}
