package angelus_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
)

const grantPolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.box]
permissions = ["create:*", "mint:*", "fork:*", "use:sandbox:dev-3"]

[roles.remote]
permissions = ["create:*", "mint:*", "use:sandbox:elsewhere"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[[bind]]
role = "box"
principals = ["sandbox:dev-3"]

[[bind]]
role = "remote"
principals = ["user:remote"]
`

type grantRig struct {
	h       map[string]func(context.Context, json.RawMessage) (any, error)
	backend *store.XwalBackend
	cwd     string
	policy  string
	a       *angelus.Angelus
	hs      *angelus.Handlers
}

const defaultPolicy = "<the default policy>"

const enforcingAll = "enforce_key_grants = true\nenforce_child_policy = true\nenforce_lineage_reach = true\nenforce_quota = true\n"

func newGrantRig(t *testing.T) grantRig {
	t.Helper()
	return newRigWith(t, grantPolicy)
}

func newRigWith(t *testing.T, policyText string) grantRig {
	t.Helper()
	return newRigConfigured(t, policyText, "")
}

func newRigConfigured(t *testing.T, policyText, extraConfig string) grantRig {
	t.Helper()
	return newRigProviding(t, policyText, extraConfig, func(_ string, knobs provider.Knobs) (provider.Provider, error) {
		return &leasedMock{lease: knobs.Lease}, nil
	})
}

func newRigProviding(t *testing.T, policyText, extraConfig string, factory func(string, provider.Knobs) (provider.Provider, error), opts ...func(*angelus.ServerConfig)) grantRig {
	t.Helper()
	return newRigStoring(t, policyText, extraConfig, factory, nil, opts...)
}

func newRigStoring(t *testing.T, policyText, extraConfig string, factory func(string, provider.Knobs) (provider.Provider, error), storeOpts []store.BackendOption, opts ...func(*angelus.ServerConfig)) grantRig {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "outfits"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"mock":             "[system]\nprovider = \"mock\"\nmodel = \"m\"\n",
		"judged":           "[system]\nprovider = \"mock\"\nmodel = \"m\"\nsandbox = \"judge\"\n",
		"host-seat":        hostSeat,
		"judged-chat":      "[system]\nprovider = \"mock\"\nmodel = \"m\"\nsandbox = \"judge\"\nttl = \"24h\"\nkeepalive = \"24h\"\n",
		"long-lived":       "[system]\nprovider = \"mock\"\nmodel = \"m\"\nttl = \"24h\"\n",
		"short-lived":      "[system]\nprovider = \"mock\"\nmodel = \"m\"\nttl = \"1m\"\n",
		"lasting":          "[system]\nprovider = \"mock\"\nmodel = \"m\"\nttl = \"24h\"\nkeepalive = \"24h\"\n",
		"judged-elsewhere": "[system]\nprovider = \"anthropic\"\nmodel = \"m\"\nsandbox = \"judge\"\n",
		"seatfull":         "[system]\nprovider = \"mock\"\nmodel = \"m\"\nsandbox = \"judge\"\nscopes = [\"*:*\"]\n[system.fanout]\nmax_children = 4\n",
		"runtimebad":       "[system]\nprovider = \"mock\"\nmodel = \"m\"\n[runtime]\nforked_from = \"x\"\n",
		"lanepolicy":       "[system]\nprovider = \"mock\"\nmodel = \"m\"\n[system.child_policy]\nsystem.scopes = [\"send:parent\", \"read:aria:self\"]\nmantra = \"a lane\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "outfits", name+".toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self := strconv.Itoa(os.Getuid())
	policy, authzConfig := "", "[authz]\n"+enforcingAll
	if policyText != defaultPolicy {
		policy, authzConfig = filepath.Join(dir, "policy.toml"), authzConfig+"policy = \"policy.toml\"\n"
		if err := os.WriteFile(policy, []byte(strings.ReplaceAll(policyText, "SELF", self)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(extraConfig, "[authz]\n") {
		extraConfig, authzConfig = strings.Replace(extraConfig, "[authz]\n", authzConfig, 1), ""
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(authzConfig+extraConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := store.NewXwalBackend(t.TempDir(), 0, storeOpts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	a := angelus.New(angelus.Config{RuntimeDir: testRuntimeDir(t, dir), Backend: backend})
	peer, err := authz.NewPeercred(uint32(os.Getuid()), config.PeercredConfig{})
	if err != nil {
		t.Fatal(err)
	}
	a.Peercred = peer
	if a.Owner, err = authz.OwnerOf(loaded.Config.Authz, peer.Self()); err != nil {
		t.Fatal(err)
	}
	a.Settings = loaded
	a.Policies = authz.NewPolicies(a.Owner, angelus.StoreFacts(backend))
	a.Policies.SetBoxes(loaded.BoxesWithEndpoints())
	a.Policies.SetBoxesRequiringClaim(loaded.BoxesRequiringClaim())
	if err := a.Policies.Reload(policy); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := angelus.ServerConfig{
		Angelus:         a,
		Config:          loaded,
		Ctx:             ctx,
		ProviderFactory: factory,
	}
	for _, o := range opts {
		o(&cfg)
	}
	hs := angelus.NewHandlers(cfg)
	t.Cleanup(func() {
		for _, id := range backend.ConversationIDs() {
			raw, _ := json.Marshal(rpc.KillRequest{FigaroID: id, Recursive: true, Now: true})
			_, _ = hs.Map[rpc.MethodKill](asOwner(), raw)
		}
	})
	h := map[string]func(context.Context, json.RawMessage) (any, error){}
	for k, v := range hs.Map {
		h[k] = v
	}
	a.Handlers = hs.Map
	a.RemoveAria = hs.RemoveAria
	a.RemoveAriaIf = hs.RemoveAriaIf
	a.PurgeAriaIf = hs.PurgeAriaIf
	return grantRig{h: h, backend: backend, cwd: t.TempDir(), policy: policy, a: a, hs: hs}
}

func as(kind, id string) context.Context {
	return authz.WithPrincipal(context.Background(), rpc.Principal{Kind: rpc.PrincipalKind(kind), ID: id})
}

func (r grantRig) create(ctx context.Context, outfit string) (rpc.CreateResponse, error) {
	raw, _ := json.Marshal(rpc.CreateRequest{Outfits: []string{outfit}, Cwd: r.cwd})
	out, err := r.h[rpc.MethodCreate](ctx, raw)
	if err != nil {
		return rpc.CreateResponse{}, err
	}
	return out.(rpc.CreateResponse), nil
}

func (r grantRig) sandboxOf(t *testing.T, id string) string {
	t.Helper()
	snap, err := r.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if s := snap.Lookup("system.sandbox"); s != nil {
		return *s
	}
	return ""
}

func TestTheOwnerCreatesOnLocalAsBefore(t *testing.T) {
	r := newGrantRig(t)
	resp, err := r.create(as("user", strconv.Itoa(os.Getuid())), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := r.backend.Meta(resp.FigaroID); m == nil || m.MintedBy != "user:"+strconv.Itoa(os.Getuid()) {
		t.Fatalf("minted_by %+v", m)
	}
}

func TestACallerWithoutUseOnTheSandboxIsRefused(t *testing.T) {
	r := newGrantRig(t)
	_, err := r.create(as("user", "remote"), "mock")
	if err == nil || !strings.Contains(err.Error(), `sandbox "local"`) {
		t.Fatalf("err %v", err)
	}
	if n := len(r.backend.ConversationIDs()); n != 0 {
		t.Fatalf("a refused birth left %d aria(s) behind", n)
	}
}

// A sandbox principal's arias are pinned to its own sandbox. dev-3 names
// no configured box, so the pinned birth fails at the sandbox open, which
// shows both the pin and that the failed birth is cleaned up.
func TestASandboxPrincipalIsPinnedToItsOwnSandbox(t *testing.T) {
	r := newGrantRig(t)
	_, err := r.create(as("sandbox", "dev-3"), "mock")
	if err == nil || !strings.Contains(err.Error(), `unknown provider "dev-3"`) {
		t.Fatalf("err %v", err)
	}
	if n := len(r.backend.ConversationIDs()); n != 0 {
		t.Fatalf("a failed birth left %d aria(s) behind", n)
	}
}

func TestAForkBySandboxOfALocalAriaIsPinnedToTheSandbox(t *testing.T) {
	r := newGrantRig(t)
	parent, err := r.create(as("user", strconv.Itoa(os.Getuid())), "mock")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: parent.FigaroID})
	out, err := r.h[rpc.MethodFork](as("sandbox", "dev-3"), raw)
	if err != nil {
		t.Fatal(err)
	}
	alt := out.(rpc.ForkResponse).Alternative
	if got := r.sandboxOf(t, alt); got != "dev-3" {
		t.Fatalf("the fork runs in sandbox %q", got)
	}
	if got := r.sandboxOf(t, parent.FigaroID); got != "" {
		t.Fatalf("the parent moved to %q", got)
	}
	m, _ := r.backend.Meta(alt)
	if p, _ := jkauthz.ParsePrincipal(m.MintedBy); p != (jkauthz.Principal{Kind: jkauthz.KindSandbox, ID: "dev-3"}) {
		t.Fatalf("minted_by %q", m.MintedBy)
	}
}

func TestOutfitReloadReloadsThePolicyAndKeepsItWhenTheNewOneIsBroken(t *testing.T) {
	r := newGrantRig(t)
	remote := as("user", "remote")
	if _, err := r.create(remote, "mock"); err == nil {
		t.Fatal("remote created on local before the grant")
	}
	widened := strings.ReplaceAll(grantPolicy, "SELF", strconv.Itoa(os.Getuid())) + `
[[bind]]
role = "owner"
principals = ["user:remote"]
`
	if err := os.WriteFile(r.policy, []byte(widened), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h[rpc.MethodOutfitReload](as("user", strconv.Itoa(os.Getuid())), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.create(remote, "mock"); err != nil {
		t.Fatalf("after the reload: %v", err)
	}
	if err := os.WriteFile(r.policy, []byte("[roles.broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h[rpc.MethodOutfitReload](as("user", strconv.Itoa(os.Getuid())), nil); err == nil {
		t.Fatal("a broken policy reloaded without complaint")
	}
	if _, err := r.create(remote, "mock"); err != nil {
		t.Fatalf("a failed reload dropped the serving policy: %v", err)
	}
}
