package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func (r *reloadRig) configure(req rpc.ConfigureRequest) error {
	ctx := authz.WithPrincipal(authz.WithDoor(context.Background(), authz.DoorLocal), rpc.Principal{Kind: rpc.PrincipalUser, ID: "1000"})
	raw, _ := json.Marshal(req)
	_, err := r.a.Handlers[rpc.MethodConfigure](ctx, raw)
	return err
}

func (r *reloadRig) runningDefault() string {
	ctx := authz.WithPrincipal(authz.WithDoor(context.Background(), authz.DoorLocal), rpc.Principal{Kind: rpc.PrincipalUser, ID: "1000"})
	out, err := r.a.Handlers[rpc.MethodOutfits](ctx, json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	return out.(rpc.OutfitsResponse).Default
}

func TestADefaultOutfitChangeLeavesAPendingHandEditUnapplied(t *testing.T) {
	r := newReloadRig(t)
	door := r.path("chat", "door", "door.sock")
	r.write(rigBox{name: "chat", door: door})
	if err := r.configure(rpc.ConfigureRequest{DefaultOutfit: "seat"}); err != nil {
		t.Fatal(err)
	}
	if got := r.runningDefault(); got != "seat" {
		t.Fatalf("running default_outfit = %q, want seat", got)
	}
	if err := reaches(t, door); err == nil {
		t.Fatal("setting default_outfit applied a hand edit that waits for a refresh")
	}
	if err := r.refresh(); err != nil {
		t.Fatal(err)
	}
	if err := reaches(t, door); err != nil {
		t.Fatalf("canary: the hand edit never opens its door on refresh: %v", err)
	}
	if got := r.runningDefault(); got != "seat" {
		t.Fatalf("after the refresh default_outfit = %q, want the written seat", got)
	}
}

func TestARefreshThatChangesAStartOnlyKeyIsRefusedByNameAndAppliesNothing(t *testing.T) {
	r := newReloadRig(t)
	door := r.path("chat", "door", "door.sock")
	r.extra = "[store]\nretention_mode = \"full\"\n"
	r.write(rigBox{name: "chat", door: door})
	err := r.refresh()
	if err == nil || !strings.Contains(err.Error(), "store") || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("a start-only change was not refused by name: %v", err)
	}
	if err := reaches(t, door); err == nil {
		t.Fatal("a refused refresh opened a box door")
	}
}

func TestAPolicyThatDoesNotCompileLeavesTheDoorsAndTheConfigAsTheyWere(t *testing.T) {
	r := newReloadRig(t)
	policy := filepath.Join(r.dir, "policy.toml")
	if err := os.WriteFile(policy, []byte("this is = = not toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	door := r.path("chat", "door", "door.sock")
	r.extra = "default_outfit = \"pending\"\n[authz]\npolicy = \"policy.toml\"\n"
	r.write(rigBox{name: "chat", door: door})
	if err := r.refresh(); err == nil {
		t.Fatal("a policy that does not compile was accepted")
	}
	if err := reaches(t, door); err == nil {
		t.Fatal("a refresh refused at the policy opened a box door first")
	}
	if got := r.runningDefault(); got == "pending" {
		t.Fatal("a refresh refused at the policy swapped the config first")
	}
}
