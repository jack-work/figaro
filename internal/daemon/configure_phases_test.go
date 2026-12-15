package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
)

func (r *reloadRig) configure(req rpc.ConfigureRequest) error {
	ctx := authz.WithPrincipal(authz.WithEndpoint(context.Background(), authz.EndpointLocal), rpc.Principal{Kind: rpc.PrincipalUser, ID: "1000"})
	raw, _ := json.Marshal(req)
	_, err := r.a.Handlers[rpc.MethodConfigure](ctx, raw)
	return err
}

func (r *reloadRig) runningDefault() string {
	ctx := authz.WithPrincipal(authz.WithEndpoint(context.Background(), authz.EndpointLocal), rpc.Principal{Kind: rpc.PrincipalUser, ID: "1000"})
	out, err := r.a.Handlers[rpc.MethodOutfits](ctx, json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	return out.(rpc.OutfitsResponse).Default
}

func TestADefaultOutfitChangeLeavesAPendingHandEditUnapplied(t *testing.T) {
	r := newReloadRig(t)
	endpoint := r.path("chat", "endpoint", "endpoint.sock")
	r.write(rigBox{name: "chat", endpoint: endpoint})
	if err := r.configure(rpc.ConfigureRequest{DefaultOutfit: "seat"}); err != nil {
		t.Fatal(err)
	}
	if got := r.runningDefault(); got != "seat" {
		t.Fatalf("running default_outfit = %q, want seat", got)
	}
	if err := reaches(t, endpoint); err == nil {
		t.Fatal("setting default_outfit applied a hand edit that waits for a refresh")
	}
	if err := r.refresh(); err != nil {
		t.Fatal(err)
	}
	if err := reaches(t, endpoint); err != nil {
		t.Fatalf("canary: the hand edit never opens its endpoint on refresh: %v", err)
	}
	if got := r.runningDefault(); got != "seat" {
		t.Fatalf("after the refresh default_outfit = %q, want the written seat", got)
	}
}

func TestARefreshThatChangesAStartOnlyKeyIsRefusedByNameAndAppliesNothing(t *testing.T) {
	r := newReloadRig(t)
	endpoint := r.path("chat", "endpoint", "endpoint.sock")
	r.extra = "[store]\nretention_mode = \"full\"\n"
	r.write(rigBox{name: "chat", endpoint: endpoint})
	err := r.refresh()
	if err == nil || !strings.Contains(err.Error(), "store") || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("a start-only change was not refused by name: %v", err)
	}
	if err := reaches(t, endpoint); err == nil {
		t.Fatal("a refused refresh opened a box endpoint")
	}
}

func TestAPolicyThatDoesNotCompileLeavesTheEndpointsAndTheConfigAsTheyWere(t *testing.T) {
	r := newReloadRig(t)
	policy := filepath.Join(r.dir, "policy.toml")
	if err := os.WriteFile(policy, []byte("this is = = not toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := r.path("chat", "endpoint", "endpoint.sock")
	r.extra = "default_outfit = \"pending\"\n[authz]\npolicy = \"policy.toml\"\n"
	r.write(rigBox{name: "chat", endpoint: endpoint})
	if err := r.refresh(); err == nil {
		t.Fatal("a policy that does not compile was accepted")
	}
	if err := reaches(t, endpoint); err == nil {
		t.Fatal("a refresh refused at the policy opened a box endpoint first")
	}
	if got := r.runningDefault(); got == "pending" {
		t.Fatal("a refresh refused at the policy swapped the config first")
	}
}

func TestADaemonOnItsBaseAloneRefusesEveryConfigWrite(t *testing.T) {
	r := newReloadRig(t)
	base := r.dir
	loaded, err := config.LoadLayers(filepath.Join(t.TempDir(), "unused"), []string{base}, true)
	if err != nil {
		t.Fatal(err)
	}
	r.a.Settings = loaded
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.a.Handlers = angelus.NewHandlers(angelus.ServerConfig{Angelus: r.a, Config: loaded, Ctx: ctx}).Map
	for _, req := range []rpc.ConfigureRequest{
		{DefaultOutfit: "seat"},
		{Outfit: "fresh", Body: "[system]\nmodel = \"m\"\n"},
	} {
		if err := r.configure(req); err == nil || !strings.Contains(err.Error(), "Nix source") {
			t.Fatalf("%+v: got %v", req, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "outfits", "fresh.toml")); !os.IsNotExist(err) {
		t.Fatal("a refused write left a file in the base")
	}
	if err := r.configure(rpc.ConfigureRequest{Refresh: true}); err != nil {
		t.Fatalf("a refresh of a base-only daemon: %v", err)
	}
}

func TestAStoreLinkedOutfitIsKeptAndANewOutfitLandsBesideIt(t *testing.T) {
	t.Setenv(config.BaseEnv, "")
	r := newReloadRig(t)
	store := t.TempDir()
	body := "[system]\nmodel = \"m\"\n"
	if err := os.WriteFile(filepath.Join(store, "seat.toml"), []byte(body), 0o444); err != nil {
		t.Fatal(err)
	}
	link := r.path("outfits", "seat.toml")
	if err := os.Symlink(filepath.Join(store, "seat.toml"), link); err != nil {
		t.Fatal(err)
	}
	err := r.configure(rpc.ConfigureRequest{Outfit: "seat", Body: "[system]\nmodel = \"x\"\n"})
	if err == nil || strings.Contains(err.Error(), "base") {
		t.Fatalf("an outfit over a linked one: %v", err)
	}
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(store, "seat.toml") {
		t.Fatalf("the link was replaced: %q %v", target, err)
	}
	if err := r.configure(rpc.ConfigureRequest{Outfit: "fresh", Body: body}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(r.path("outfits", "fresh.toml")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the new outfit: %v", err)
	}
	if err := r.configure(rpc.ConfigureRequest{DefaultOutfit: "seat"}); err != nil {
		t.Fatalf("default_outfit with linked outfits and no base: %v", err)
	}
}

func TestAnOutfitCreateThroughAnOutfitsLinkIntoABaseIsRefused(t *testing.T) {
	r := newReloadRig(t)
	base, overlay := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "providers"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "providers"), filepath.Join(overlay, "outfits")); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadLayers(overlay, []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	r.a.Settings = loaded
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.a.Handlers = angelus.NewHandlers(angelus.ServerConfig{Angelus: r.a, Config: loaded, Ctx: ctx}).Map
	err = r.configure(rpc.ConfigureRequest{Outfit: "gw", Body: "base_url = \"http://x\"\n"})
	if err == nil || !strings.Contains(err.Error(), "config base") {
		t.Fatalf("an outfit create through a link into a base: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "providers", "gw.toml")); !os.IsNotExist(err) {
		t.Fatalf("the outfit create wrote into the base: %v", err)
	}
}
