package angelus_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/jkauthz"
	"github.com/stretchr/testify/require"
)

const childrenPolicy = `
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[roles.host]
permissions = ["create:*", "mint:*", "fork:*", "read:*", "set:*", "succeed:*", "use:sandbox:sandbox"%s]

[[bind]]
role = "host"
principals = ["sandbox:host@local:box"]

[roles.forker]
permissions = ["create:*", "mint:*", "fork:*", "read:*", "use:sandbox:local"]

[[bind]]
role = "forker"
principals = ["user:forker"]
`

const hostSeat = "[system]\nprovider = \"mock\"\nmodel = \"m\"\nsandbox = \"host\"\n"

func childrenRig(t *testing.T, hostUsesHost bool) grantRig {
	t.Helper()
	host, sandbox := serveBox(t), serveBox(t)
	use := ""
	if hostUsesHost {
		use = `, "use:sandbox:host"`
	}
	boxes := fmt.Sprintf("[sandbox.boxes.host]\nexec = %q\nchildren = \"sandbox\"\noutfits = [\"*\"]\n[sandbox.boxes.sandbox]\nexec = %q\noutfits = [\"*\"]\n", host.sock, sandbox.sock)
	return newRigProviding(t, fmt.Sprintf(childrenPolicy, use), boxes, func(string, provider.Knobs) (provider.Provider, error) {
		return &mockProviderForIntegration{}, nil
	})
}

func hostBox() context.Context {
	return authz.WithEndpoint(as("sandbox", "host@"+authz.BoxScope), authz.EndpointBox)
}

type claimant struct {
	ctx    context.Context
	figaro string
}

func asHostFigaro(id string) claimant { return claimant{hostBox(), id} }

func (r grantRig) callAs(c claimant, method string, req any) (any, error) {
	raw, err := rpc.WithCaller(req, c.figaro, nil)
	if err != nil {
		return nil, err
	}
	return r.h[method](c.ctx, raw)
}

func (r grantRig) hostSeated(t *testing.T, grants ...string) string {
	t.Helper()
	made, err := r.create(asOwner(), "host-seat")
	require.NoError(t, err)
	require.Equal(t, "host", r.sandboxOf(t, made.FigaroID), "canary: the owner seats a figaro in host")
	if len(grants) > 0 {
		raw := withAria(t, made.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.OutfitGrantsKey: grants})})
		_, err := r.h[rpc.MethodSet](asOwner(), raw)
		require.NoError(t, err)
	}
	return made.FigaroID
}

func TestEveryBirthFromABoxWithChildrenLandsInItsChildrensBox(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t, "host-seat", "mock")
	from := asHostFigaro(parent)

	births := map[string]func() (string, error){
		"fork": func() (string, error) {
			out, err := r.callAs(from, rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
			if err != nil {
				return "", err
			}
			return out.(rpc.ForkResponse).Alternative, nil
		},
		"fork naming host": func() (string, error) {
			out, err := r.callAs(from, rpc.MethodFork, rpc.ForkRequest{FigaroID: parent, Patch: sandboxPatch("host")})
			if err != nil {
				return "", err
			}
			return out.(rpc.ForkResponse).Alternative, nil
		},
		"fork by the owner": func() (string, error) {
			out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
			if err != nil {
				return "", err
			}
			return out.(rpc.ForkResponse).Alternative, nil
		},
		"new": func() (string, error) {
			out, err := r.callAs(from, rpc.MethodCreate, rpc.CreateRequest{Outfits: []string{"mock"}, Cwd: r.cwd})
			if err != nil {
				return "", err
			}
			return out.(rpc.CreateResponse).FigaroID, nil
		},
		"new dressed for host": func() (string, error) {
			out, err := r.callAs(from, rpc.MethodCreate, rpc.CreateRequest{Outfits: []string{"host-seat"}, Cwd: r.cwd})
			if err != nil {
				return "", err
			}
			return out.(rpc.CreateResponse).FigaroID, nil
		},
		"new by the box, claiming no figaro": func() (string, error) {
			out, err := r.call(hostBox(), rpc.MethodCreate, rpc.CreateRequest{Outfits: []string{"mock"}, Cwd: r.cwd})
			if err != nil {
				return "", err
			}
			return out.(rpc.CreateResponse).FigaroID, nil
		},
		"mint": func() (string, error) {
			out, err := r.callAs(from, rpc.MethodFormBind, rpc.FormBindRequest{Outfits: []string{"mock"}})
			if err != nil {
				return "", err
			}
			return out.(rpc.FormBindResponse).FigaroID, nil
		},
	}
	for name, birth := range births {
		id, err := birth()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := r.sandboxOf(t, id); got != "sandbox" {
			t.Errorf("%s: born in %q, want sandbox", name, got)
		}
	}
}

func TestAFigaroInABoxWithChildrenMintingThroughTheOwnersSocketBearsIntoItsChildrensBox(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t, "mock")
	_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, parent, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ScopesKey: []string{"*:*"}})}))
	require.NoError(t, err)
	out, err := r.callAs(claimant{asOwner(), parent}, rpc.MethodCreate, rpc.CreateRequest{Outfits: []string{"mock"}, Cwd: r.cwd})
	require.NoError(t, err)
	require.Equal(t, "sandbox", r.sandboxOf(t, out.(rpc.CreateResponse).FigaroID))
}

func TestTheOwnerMovesAChildOfABoxWithChildrenBackIntoThatBox(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t)
	out, err := r.callAs(asHostFigaro(parent), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.NoError(t, err)
	child := out.(rpc.ForkResponse).Alternative
	require.Equal(t, "sandbox", r.sandboxOf(t, child))
	_, err = r.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: *sandboxPatch("host")}))
	require.NoError(t, err)
	require.Equal(t, "host", r.sandboxOf(t, child), "the owner's move did not land")
}

func (r grantRig) seatOn(t *testing.T, holder string, keys map[string]any) string {
	t.Helper()
	keys["target-aria"] = holder
	id, _, err := r.backend.CreateForm("", *heldPatch(t, keys))
	require.NoError(t, err)
	return id
}

func (r grantRig) seatFork(t *testing.T, holder, role string, outfits ...string) (string, error) {
	t.Helper()
	out, err := r.callAs(asHostFigaro(holder), rpc.MethodFork, rpc.ForkRequest{FigaroID: holder, Seat: role, Outfits: outfits})
	if err != nil {
		return "", err
	}
	return out.(rpc.ForkResponse).Alternative, nil
}

func TestASuccessorFromABoxWithChildrenTakesTheBoxOnlyFromAnOutfitItMayUse(t *testing.T) {
	t.Run("no outfit", func(t *testing.T) {
		r := childrenRig(t, true)
		holder := r.hostSeated(t, "host-seat")
		next, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat"}))
		require.NoError(t, err)
		require.Equal(t, "sandbox", r.sandboxOf(t, next), "the successor inherited host")
	})
	t.Run("the outfit, granted, with use", func(t *testing.T) {
		r := childrenRig(t, true)
		holder := r.hostSeated(t, "host-seat")
		next, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat"}), "host-seat")
		require.NoError(t, err)
		require.Equal(t, "host", r.sandboxOf(t, next))
	})
	t.Run("the role's outfit, granted, with use", func(t *testing.T) {
		r := childrenRig(t, true)
		holder := r.hostSeated(t, "host-seat")
		next, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat", "succession-policy": map[string]any{"outfit": "host-seat"}}))
		require.NoError(t, err)
		require.Equal(t, "host", r.sandboxOf(t, next))
	})
	t.Run("the outfit, not granted", func(t *testing.T) {
		r := childrenRig(t, true)
		holder := r.hostSeated(t)
		_, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat"}), "host-seat")
		if err == nil || !strings.Contains(err.Error(), "not granted") {
			t.Fatalf("err %v, want the outfit refused", err)
		}
	})
	t.Run("the role's outfit, not granted", func(t *testing.T) {
		r := childrenRig(t, true)
		holder := r.hostSeated(t)
		next, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat", "succession-policy": map[string]any{"outfit": "host-seat"}}))
		require.NoError(t, err)
		require.Equal(t, "sandbox", r.sandboxOf(t, next))
	})
	t.Run("the outfit, granted, without use on host", func(t *testing.T) {
		r := childrenRig(t, false)
		holder := r.hostSeated(t, "host-seat")
		next, err := r.seatFork(t, holder, r.seatOn(t, holder, map[string]any{"name": "seat"}), "host-seat")
		require.NoError(t, err)
		require.Equal(t, "sandbox", r.sandboxOf(t, next), "a successor took a box its caller holds no use on")
	})
}

func hostSuccessionDaemon(t *testing.T, hostUsesSandbox bool) *successionRig {
	t.Helper()
	host, sandbox := serveBox(t), serveBox(t)
	boxes := fmt.Sprintf("[sandbox.boxes.host]\nexec = %q\nchildren = \"sandbox\"\noutfits = [\"*\"]\n[sandbox.boxes.sandbox]\nexec = %q\noutfits = [\"*\"]\n", host.sock, sandbox.sock)
	r := successionDaemonConfigured(t, boxes, map[string]string{"host-seat": "[system]\nprovider = \"mock\"\nmodel = \"heir-model\"\nsandbox = \"host\"\n"})
	policy := authz.DefaultPolicy(jkauthz.Principal{Kind: jkauthz.KindUser, ID: strconv.Itoa(os.Getuid())}, []string{"host", "sandbox"})
	if hostUsesSandbox {
		policy = strings.Replace(policy, `"use:sandbox:self",`, `"use:sandbox:self", "use:sandbox:sandbox",`, 1)
	}
	path := filepath.Join(r.dir, "policy.toml")
	require.NoError(t, os.WriteFile(path, []byte(policy), 0o600))
	r.a.Policies.SetBoxes([]string{"host", "sandbox"})
	require.NoError(t, r.a.Policies.Reload(path))
	return r
}

func TestADaemonSuccessorIsNotPinnedIntoABoxItsPredecessorsBoxMayNotUse(t *testing.T) {
	r := hostSuccessionDaemon(t, false)
	old := r.aria(succeeding(nil))
	ownerSets(t, r.a, old, map[string]any{"system.sandbox": "host"})
	role := r.role(old, map[string]any{"name": "warden"})
	r.cross(old)
	r.requireUnretiredAndPaged(old, "", `sandbox "sandbox"`, role)
	for _, id := range r.arias() {
		require.NotEqual(t, "sandbox", r.key(id, "system.sandbox"), "a successor landed in a box its predecessor's box holds no use on")
	}
}

func TestADaemonSuccessionFromABoxWithChildrenTakesTheBoxOnlyFromAnOutfitItMayUse(t *testing.T) {
	for name, c := range map[string]struct {
		outfit string
		grants []string
		want   string
	}{
		"no outfit":                      {want: "sandbox"},
		"the role's outfit, granted":     {outfit: "host-seat", grants: []string{"host-seat"}, want: "host"},
		"the role's outfit, not granted": {outfit: "host-seat", want: "sandbox"},
	} {
		t.Run(name, func(t *testing.T) {
			r := hostSuccessionDaemon(t, true)
			old := r.aria(succeeding(nil))
			keys := map[string]any{"system.sandbox": "host"}
			if c.grants != nil {
				keys[form.OutfitGrantsKey] = c.grants
			}
			ownerSets(t, r.a, old, keys)
			role := map[string]any{"name": "warden"}
			if c.outfit != "" {
				role["succession-policy"] = map[string]any{"outfit": c.outfit}
			}
			r.role(old, role)
			next := r.heldAtItsRamp(old)
			require.Equal(t, c.want, r.key(next, "system.sandbox"))
		})
	}
}

func TestADaemonSuccessorDressedInItsPredecessorsOutfitStaysInTheBoxOnlyWhenTheOutfitIsGranted(t *testing.T) {
	for name, c := range map[string]struct {
		grants []string
		want   string
	}{
		"granted":     {grants: []string{"host-seat"}, want: "host"},
		"not granted": {want: "sandbox"},
	} {
		t.Run(name, func(t *testing.T) {
			r := hostSuccessionDaemon(t, true)
			created, err := r.acli.Create(r.ctx, dress(t, "host-seat"), nil)
			require.NoError(t, err)
			old := created.FigaroID
			r.p.set(func() { r.p.known[old] = true })
			keys := map[string]any{"system.retirement": succeeding(nil)}
			if c.grants != nil {
				keys[form.OutfitGrantsKey] = c.grants
			}
			ownerSets(t, r.a, old, keys)
			require.Equal(t, "host", r.key(old, "system.sandbox"), "canary: the predecessor runs in host")
			require.Equal(t, "host-seat", r.key(old, "system.outfit_name"), "canary: the predecessor is dressed in host-seat")
			r.role(old, map[string]any{"name": "warden"})
			next := r.heldAtItsRamp(old)
			require.Equal(t, c.want, r.key(next, "system.sandbox"))
		})
	}
}

func TestABirthIntoTheChildrensBoxNeedsUseOnIt(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t)
	before := len(r.backend.ConversationIDs())
	_, err := r.call(as("user", "forker"), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	if err == nil || !strings.Contains(err.Error(), `sandbox "sandbox"`) {
		t.Fatalf("err %v, want the fork refused for want of use on sandbox", err)
	}
	require.Len(t, r.backend.ConversationIDs(), before, "a refused birth left an aria behind")
	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.NoError(t, err, "canary: the owner, who holds use on sandbox, forks the same figaro")
	require.Equal(t, "sandbox", r.sandboxOf(t, out.(rpc.ForkResponse).Alternative))
}

func TestAForkPinnedIntoTheChildrensBoxDropsItsParentsHostCwd(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t)
	_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, parent, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{"system.cwd": r.cwd})}))
	require.NoError(t, err)
	out, err := r.callAs(asHostFigaro(parent), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.NoError(t, err)
	child := out.(rpc.ForkResponse).Alternative
	require.Equal(t, "sandbox", r.sandboxOf(t, child))
	_, held := keyOn(t, r, child, "system.cwd")
	require.False(t, held, "a child pinned into sandbox kept its parent's host path as system.cwd")
	cwd, _ := keyOn(t, r, parent, "system.cwd")
	require.JSONEq(t, fmt.Sprintf("%q", r.cwd), string(cwd), "canary: the parent keeps its own")
}

func TestAnImportByAFigaroInABoxWithChildrenLandsInItsChildrensBox(t *testing.T) {
	r := childrenRig(t, true)
	parent := r.hostSeated(t)
	out, err := r.callAs(claimant{asOwner(), parent}, rpc.MethodImport, rpc.ImportRequest{Outfit: "mock", Form: *heldPatch(t, map[string]any{"mantra": "imported"})})
	require.NoError(t, err)
	require.Equal(t, "sandbox", r.sandboxOf(t, out.(rpc.ImportResponse).FigaroID))
	plain, err := r.call(asOwner(), rpc.MethodImport, rpc.ImportRequest{Outfit: "mock", Form: *heldPatch(t, map[string]any{"mantra": "imported", "system.sandbox": "host"})})
	require.NoError(t, err)
	require.Equal(t, "host", r.sandboxOf(t, plain.(rpc.ImportResponse).FigaroID), "canary: the owner's own import names host and lands there")
}
