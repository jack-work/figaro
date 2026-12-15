package angelus_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

// El Inspector XV: a claim for a figaro the store does not hold ran with no
// figaro ceiling, so a killed scoped child's lingering agent kept the owner's
// authority on its in-process calls. Such a claim is now refused there. At
// an endpoint the claim is the caller's assertion and an unheld one names a
// figaro elsewhere (a forwarding node's, or FIGARO_ARIA from another
// daemon's shell), so it is dropped and the caller's own authority decides.
func TestACallClaimingAFigaroNotHeldIsRefused(t *testing.T) {
	r, p, x, _ := guardChain(t)
	narrow(t, r, x, "read:*")
	target, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	t1 := target.FigaroID
	if _, err := killAs(r, rpc.KillRequest{FigaroID: p, Recursive: true, Now: true}); err != nil {
		t.Fatal(err)
	}
	if !absent(r, x) {
		t.Fatal("control: kill -r did not take X")
	}

	onT1 := []struct {
		name   string
		method string
		req    any
	}{
		{"read", rpc.MethodRead, rpc.ReadRequest{FigaroID: t1}},
		{"set", rpc.MethodSet, rpc.SetRequest{Patch: grantsPatch(t, []string{"read:*"})}},
		{"kill", rpc.MethodKill, rpc.KillRequest{FigaroID: t1, Now: true}},
	}
	create, _ := json.Marshal(rpc.CreateRequest{Outfits: []string{"mock"}, Cwd: r.cwd})
	endpoints := []struct {
		name string
		ctx  context.Context
	}{
		{"in-process", authz.WithEndpoint(asOwner(), authz.EndpointInProcess)},
		{"no endpoint", asOwner()},
	}
	for _, claim := range []string{x, "0123456789abcdef0123456789abcdef"} {
		for _, endpoint := range endpoints {
			for _, c := range onT1 {
				if _, err := r.h[c.method](endpoint.ctx, claimed(t, claim, withAria(t, t1, c.req))); err == nil {
					t.Errorf("%s claiming %s: %s on the owner's aria ran", endpoint.name, claim[:8], c.name)
				}
			}
			_, err := r.h[rpc.MethodCreate](endpoint.ctx, claimed(t, claim, create))
			if err == nil || !strings.Contains(err.Error(), "figaro:"+claim+" is not held here") {
				t.Errorf("%s claiming %s: create = %v, want refused as not held", endpoint.name, claim[:8], err)
			}
		}
	}
	if absent(r, t1) {
		t.Fatal("a refused kill took the owner's aria")
	}
	if got := scopesOf(t, r, t1); got != "" {
		t.Fatalf("a refused set narrowed the owner's aria to %s", got)
	}

	for _, d := range []authz.Endpoint{authz.EndpointLocal, authz.EndpointNode} {
		if _, err := r.h[rpc.MethodRead](authz.WithEndpoint(asOwner(), d), claimed(t, x, withAria(t, t1, rpc.ReadRequest{FigaroID: t1}))); err != nil {
			t.Errorf("%s endpoint: a claim not held here is dropped and the caller's own authority reads: %v", d, err)
		}
	}
	for _, c := range onT1 {
		if _, err := r.h[c.method](asOwner(), withAria(t, t1, c.req)); err != nil {
			t.Errorf("the owner with no claim, %s: %v", c.name, err)
		}
	}
}

// The label-only checks read the figaro off the context; a claim the local
// endpoint dropped left it empty, and the call passed as the owner's. They now
// refuse a dropped claim the way the topology guard does.
func TestTheLabelChecksRefuseADroppedClaim(t *testing.T) {
	r := newRigConfigured(t, defaultPolicy, "")
	target, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	ghost := "0123456789abcdef0123456789abcdef"
	local := authz.WithEndpoint(asOwner(), authz.EndpointLocal)
	for name, keys := range map[string]map[string]any{
		"max_children": {"system.fanout.max_children": 2},
		"quota":        {"system.fanout.quota": 2},
		"retire":       {"system.retired": "manual"},
	} {
		_, err := r.h[rpc.MethodSet](local, claimed(t, ghost, withAria(t, target.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, keys)})))
		if err == nil || !strings.Contains(err.Error(), "does not hold") {
			t.Errorf("%s with a dropped claim: %v", name, err)
		}
		if _, err := r.h[rpc.MethodSet](local, withAria(t, target.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, keys)})); err != nil {
			t.Errorf("control: the owner with no claim sets %s: %v", name, err)
		}
	}
	create, _ := json.Marshal(rpc.CreateRequest{Outfits: []string{"mock"}, Cwd: r.cwd})
	if _, err := r.h[rpc.MethodCreate](local, claimed(t, ghost, create)); err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Errorf("mint with a dropped claim: %v", err)
	}
}
