package authz

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

const readerPolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.reader]
permissions = ["read:*"]

[[bind]]
role = "owner"
principals = ["user:1000"]

[[bind]]
role = "reader"
principals = ["user:1001"]
`

func plain(kv map[string]any, remove ...string) form.Patch {
	set := map[string]json.RawMessage{}
	for k, v := range kv {
		raw, _ := json.Marshal(v)
		set[k] = raw
	}
	return form.Build(form.Snapshot{}, set, remove)
}

// A caller proven to be a figaro writes plain keys on that figaro's board
// whatever its principal's roles and the figaro's own scopes say. A claim
// alone proves nothing at an endpoint that cannot pin it.
func TestAFigaroWritesPlainKeysOnItsOwnBoardWithNoGrant(t *testing.T) {
	p := narrowed(t, readerPolicy, map[string]string{"top": `["read:*"]`})
	ok := func(context.Context, json.RawMessage) (any, error) { return "ok", nil }
	h := Guard(map[string]jkrpc.HandlerFunc{rpc.MethodSet: ok}, AriaHeader{}, Enforce(p))
	local := WithEndpoint(WithSubject(context.Background(), subject(other)), EndpointLocal)
	tool := WithToolOf(local, "kid")
	set := func(ctx context.Context, on string, req rpc.SetRequest, claim string) error {
		t.Helper()
		raw := withAriaParams(t, on, req)
		if claim != "" {
			var err error
			if raw, err = rpc.WithCaller(raw, claim, nil); err != nil {
				t.Fatal(err)
			}
		}
		_, err := Authenticated(AriaHeader{}, h[rpc.MethodSet])(ctx, raw)
		return err
	}

	for name, req := range map[string]rpc.SetRequest{
		"set a plain key":    {Patch: plain(map[string]any{"mantra": "x"})},
		"remove a plain key": {Patch: plain(nil, "mantra")},
		"set nested keys":    {Patch: plain(map[string]any{"post": map[string]any{"a": 1}})},
	} {
		if err := set(tool, "kid", req, ""); err != nil {
			t.Errorf("%s on its own board: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		ctx   context.Context
		on    string
		req   rpc.SetRequest
		claim string
	}{
		"a system key":               {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"system.ttl": "1h"})}, ""},
		"a plain key beside a ttl":   {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x", "system.ttl": "1h"})}, ""},
		"the whole system object":    {tool, "kid", rpc.SetRequest{Patch: plain(nil, "system")}, ""},
		"a runtime key":              {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"runtime.x": 1})}, ""},
		"the root replaced":          {tool, "kid", rpc.SetRequest{Patch: form.Patch{Scalar: &form.ScalarPatch{After: form.NewValue([]byte(`{}`))}}}, ""},
		"its own name":               {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"name": "x"})}, ""},
		"its own role-name":          {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"role-name": "x"})}, ""},
		"its own aria_id":            {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"aria_id": "x"})}, ""},
		"its own name removed":       {tool, "kid", rpc.SetRequest{Patch: plain(nil, "name")}, ""},
		"its own target-aria":        {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"target-aria": "top"})}, ""},
		"its own succession-policy":  {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"succession-policy": map[string]any{"outfit": "x"}})}, ""},
		"its own lifecycle.status":   {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"lifecycle.status": "routing-alias"})}, ""},
		"the parent of an owner key": {tool, "kid", rpc.SetRequest{Patch: plain(nil, "lifecycle")}, ""},
		"an identity patch":          {tool, "kid", rpc.SetRequest{}, ""},
		"outfits beside the patch":   {tool, "kid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"}), Outfits: []string{"opus"}}, ""},
		"its parent's board":         {tool, "top", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"})}, ""},
		"its child's board":          {tool, "grandkid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"})}, ""},
		"a claim with no tool":       {local, "kid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"})}, "kid"},
		"a tool claiming another":    {WithToolOf(local, "grandkid"), "kid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"})}, "kid"},
	} {
		if err := set(c.ctx, c.on, c.req, c.claim); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
}

// The host endpoint serves host services, never a figaro: a claim there is not
// bound to one, even when it names a figaro that runs in the endpoint's box.
func TestTheHostEndpointProvesNoFigaroForItsOwnBoard(t *testing.T) {
	f := lineageFakes(map[string]string{})
	f.boxed = map[string]string{"kid": "judge"}
	p := NewPolicies(me, f)
	if err := p.load([]byte(readerPolicy)); err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context, json.RawMessage) (any, error) { return "ok", nil }
	h := Guard(map[string]jkrpc.HandlerFunc{rpc.MethodSet: ok}, AriaHeader{}, Enforce(p))
	set := func(endpoint Endpoint) error {
		t.Helper()
		raw, err := rpc.WithCaller(withAriaParams(t, "kid", rpc.SetRequest{Patch: plain(map[string]any{"mantra": "x"})}), "kid", nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithEndpoint(WithSubject(context.Background(), subject(BoxPrincipal("judge"))), endpoint)
		_, err = Authenticated(AriaHeader{}, h[rpc.MethodSet])(ctx, raw)
		return err
	}
	if err := set(EndpointBox); err != nil {
		t.Fatalf("the box endpoint, claiming a figaro in its box: %v", err)
	}
	if err := set(EndpointHost); err == nil {
		t.Fatal("the host endpoint wrote a box figaro's board by claiming it")
	}
}

func withAriaParams(t *testing.T, id string, req any) json.RawMessage {
	t.Helper()
	raw, _ := json.Marshal(req)
	out, err := rpc.WithAria(raw, id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
