package angelus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

// #220: a parent that set ttl on its finished lanes still saw them a day
// later, held by the default keepalive.
func TestAnotherFigarosTTLEndsTheKeepalive(t *testing.T) {
	type setter int
	const (
		parent setter = iota
		self
		owner
	)
	cases := []struct {
		name    string
		by      setter
		ttl     string
		held    string
		want    string
		wantSet bool
	}{
		{name: "a parent's finite ttl", by: parent, ttl: "10m", want: `"0"`, wantSet: true},
		{name: "a parent's ttl over a stated keepalive", by: parent, ttl: "10m", held: "2h", want: `"2h"`, wantSet: true},
		{name: "the figaro's own ttl", by: self, ttl: "10m", want: `"24h0m0s"`, wantSet: true},
		{name: "the owner's ttl", by: owner, ttl: "10m", want: `"24h0m0s"`, wantSet: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, b, outfit := fanoutHandlers(t)
			dad, _ := b.CreateConversation(outfit)
			out, err := callFork(t, hs, rpc.ForkRequest{FigaroID: dad})
			if err != nil {
				t.Fatal(err)
			}
			kid := out.Alternative
			if tc.held != "" {
				applyKeys(t, b, kid, map[string]any{store.SystemKeepaliveKey: tc.held})
			}
			ctx := inProcess(context.Background())
			switch tc.by {
			case parent:
				ctx = authz.WithToolOf(authz.WithEndpoint(ctx, authz.EndpointLocal), dad)
			case self:
				ctx = authz.WithToolOf(authz.WithEndpoint(ctx, authz.EndpointLocal), kid)
			}
			ttl, _ := json.Marshal(tc.ttl)
			patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: ttl}, nil)
			raw, _ := json.Marshal(rpc.SetRequest{Patch: patch})
			params, err := rpc.WithAria(raw, kid)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := hs.Map[rpc.MethodSet](ctx, params); err != nil {
				t.Fatalf("set system.ttl %s: %v", tc.ttl, err)
			}
			snap, err := b.FormState(kid)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := snap.Get(store.SystemTTLKey); string(got) != string(ttl) {
				t.Fatalf("system.ttl = %s, want %s", got, ttl)
			}
			got, set := snap.Get(store.SystemKeepaliveKey)
			if set != tc.wantSet || (set && string(got) != tc.want) {
				t.Fatalf("system.keepalive = %s (set %t), want %s (set %t)", got, set, tc.want, tc.wantSet)
			}
		})
	}
}
