package angelus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

// succeed forks the holder with --seat; the successor holds the seat as long
// as the holder did, whatever its outfit or the fork's patch says, so a
// successor in a tool shell never has to make itself endless.
func TestASeatsSuccessorTakesTheHoldersLifetime(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	for name, holderTTL := range map[string]any{"endless": "0", "finite": "48h", "unset": nil} {
		t.Run(name, func(t *testing.T) {
			pred, _ := b.CreateConversation(outfit)
			if holderTTL != nil {
				applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: holderTTL})
			}
			role := mintRoleFor(t, hs, pred)
			patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: json.RawMessage(`"1h"`)}, nil)
			raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: pred, Seat: role, Patch: &patch})
			ctx := authz.WithToolOf(authz.WithEndpoint(inProcess(context.Background()), authz.EndpointLocal), pred)
			out, err := hs.Map[rpc.MethodFork](ctx, raw)
			if err != nil {
				t.Fatalf("the holder's tool shell forking its successor: %v", err)
			}
			succ := out.(rpc.ForkResponse).Alternative
			snap, err := b.FormState(succ)
			if err != nil {
				t.Fatal(err)
			}
			want := `"0"`
			if holderTTL != nil {
				want = `"` + holderTTL.(string) + `"`
			}
			if got, _ := snap.Get(store.SystemTTLKey); string(got) != want {
				t.Fatalf("the successor's system.ttl = %s, want the holder's %s", got, want)
			}
		})
	}
}

func TestAForkWithoutASeatKeepsItsOwnLifetime(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, _ := b.CreateConversation(outfit)
	applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: "0"})
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: json.RawMessage(`"1h"`)}, nil)
	out, err := callFork(t, hs, rpc.ForkRequest{FigaroID: pred, Patch: &patch})
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := b.FormState(out.Alternative)
	if got, _ := snap.Get(store.SystemTTLKey); string(got) != `"1h"` {
		t.Fatalf("a plain fork's system.ttl = %s, want its own \"1h\"", got)
	}
}

// A seat fork by another figaro is a lane, so it takes no holder's lifetime.
func TestASeatForkByAnotherFigaroKeepsItsOwnLifetime(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, _ := b.CreateConversation(outfit)
	stranger, _ := b.CreateConversation(outfit)
	applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: "0"})
	role := mintRoleFor(t, hs, pred)
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: json.RawMessage(`"1h"`)}, nil)
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: pred, Seat: role, Patch: &patch})
	ctx := authz.WithToolOf(authz.WithEndpoint(inProcess(context.Background()), authz.EndpointLocal), stranger)
	out, err := hs.Map[rpc.MethodFork](ctx, raw)
	if err != nil {
		t.Fatalf("a stranger's seat fork: %v", err)
	}
	snap, _ := b.FormState(out.(rpc.ForkResponse).Alternative)
	if got, _ := snap.Get(store.SystemTTLKey); string(got) != `"1h"` {
		t.Fatalf("a stranger's seat fork took system.ttl %s, want its own \"1h\"", got)
	}
}

func seatOwner() context.Context {
	ctx := authz.WithPrincipal(inProcess(context.Background()), rpc.Principal{Kind: rpc.PrincipalUser, ID: "1000"})
	return authz.WithEndpoint(ctx, authz.EndpointLocal)
}

func ownerSeatFor(t *testing.T, hs *Handlers, ctx context.Context, holder, parent, ttl string) string {
	t.Helper()
	keys := map[string]json.RawMessage{"name": json.RawMessage(`"seat"`)}
	if holder != "" {
		keys["target-aria"], _ = json.Marshal(holder)
	}
	if ttl != "" {
		keys[store.SystemTTLKey], _ = json.Marshal(ttl)
	}
	patch := form.Build(form.Snapshot{}, keys, nil)
	raw, _ := json.Marshal(rpc.FormCreateRequest{Parent: parent, Patch: &patch})
	out, err := hs.Map[rpc.MethodFormCreate](ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	return out.(rpc.FormCreateResponse).FormID
}

func seatForkAs(t *testing.T, hs *Handlers, caller, pred, role string) (form.Snapshot, error) {
	t.Helper()
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: pred, Seat: role})
	ctx := authz.WithToolOf(authz.WithEndpoint(inProcess(context.Background()), authz.EndpointLocal), caller)
	out, err := hs.Map[rpc.MethodFork](ctx, raw)
	if err != nil {
		return form.Snapshot{}, err
	}
	return hs.h.angelus.Backend.FormState(out.(rpc.ForkResponse).Alternative)
}

// A seat's own system.ttl only ever shortens the holder's: an endless seat
// leaves a finite holder's successor finite, since who holds a seat is not
// yet recorded well enough to trust the seat's 0 for whoever holds it.
func TestASeatsSuccessorTakesTheRolesLifetime(t *testing.T) {
	for name, tc := range map[string]struct{ holder, role, want string }{
		"endless seat, finite holder":    {"48h", "0", `"48h"`},
		"shorter seat":                   {"48h", "1h", `"1h"`},
		"longer seat keeps the holder's": {"48h", "100d", `"48h"`},
		"finite seat, endless holder":    {"0", "2h", `"2h"`},
	} {
		t.Run(name, func(t *testing.T) {
			hs, b, outfit := fanoutHandlers(t)
			pred, _ := b.CreateConversation(outfit)
			applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: tc.holder})
			role := ownerSeatFor(t, hs, seatOwner(), pred, "", tc.role)
			snap, err := seatForkAs(t, hs, pred, pred, role)
			if err != nil {
				t.Fatalf("the holder's tool shell forking its successor: %v", err)
			}
			if got, _ := snap.Get(store.SystemTTLKey); string(got) != tc.want {
				t.Fatalf("the successor's system.ttl = %s, want %s", got, tc.want)
			}
		})
	}
}

// Only the holder takes the seat's lifetime: another figaro forking with the
// seat named is a lane and stays held to the holder's.
func TestAnEndlessSeatIsNotAnotherFigarosToTake(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, _ := b.CreateConversation(outfit)
	stranger, _ := b.CreateConversation(outfit)
	applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: "48h"})
	role := ownerSeatFor(t, hs, seatOwner(), pred, "", "0")
	snap, err := seatForkAs(t, hs, stranger, pred, role)
	if err != nil {
		return
	}
	if got, _ := snap.Get(store.SystemTTLKey); string(got) == `"0"` {
		t.Fatal("a stranger's seat fork took the seat's endless lifetime")
	}
}

// The seat's lifetime is trusted because no figaro writes it: a holder may
// not make its own seat endless and then succeed into it.
func TestAHolderMayNotMakeItsSeatEndless(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, _ := b.CreateConversation(outfit)
	applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: "48h"})
	role := mintRoleFor(t, hs, pred)
	raw, _ := json.Marshal(rpc.SetRequest{Patch: form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: json.RawMessage(`"0"`)}, nil)})
	raw, err := rpc.WithAria(raw, role)
	if err != nil {
		t.Fatal(err)
	}
	ctx := authz.WithToolOf(authz.WithEndpoint(inProcess(context.Background()), authz.EndpointLocal), pred)
	if _, err := hs.Map[rpc.MethodSet](ctx, raw); err == nil {
		t.Fatal("the holder's tools set system.ttl 0 on its own seat")
	}
}

// A copy of an endless seat carries its system.ttl, but no figaro wrote it
// there for the copy, so it is not the owner's word and gives nothing.
func TestACopiedSeatsLifetimeIsNotHonoured(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, _ := b.CreateConversation(outfit)
	applyKeys(t, b, pred, map[string]any{store.SystemTTLKey: "48h"})
	seat := ownerSeatFor(t, hs, seatOwner(), "elsewhere", "", "0")
	tools := authz.WithToolOf(seatOwner(), pred)
	copied := ownerSeatFor(t, hs, tools, "", seat, "")
	applyKeys(t, b, copied, map[string]any{"target-aria": pred})
	if got := leaf(t, hs.h, copied, store.SystemTTLKey); got != `"0"` {
		t.Fatalf("the copy's system.ttl = %s; the test needs it to inherit 0", got)
	}
	snap, err := seatForkAs(t, hs, pred, pred, copied)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := snap.Get(store.SystemTTLKey); string(got) != `"48h"` {
		t.Fatalf("the successor's system.ttl = %s, want the holder's 48h: a copied seat is no grant", got)
	}
}

// A role a tool mints with cast is judged as a new form, as form.create
// judges one: an endless figaro holds system.ttl 0, but that is not leave to
// write 0 onto a form it mints at the root.
func TestACastMintedRoleIsJudgedAsANewFormNotAgainstTheCaster(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	endless, _ := b.CreateConversation(outfit)
	applyKeys(t, b, endless, map[string]any{store.SystemTTLKey: "0"})
	rp := form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"r"`), store.SystemTTLKey: json.RawMessage(`"0"`)}, nil)
	raw, _ := json.Marshal(rpc.CastRequest{RolePatch: &rp})
	raw, _ = rpc.WithAria(raw, endless)
	out, err := hs.Map[rpc.MethodCast](authz.WithToolOf(seatOwner(), endless), raw)
	if err == nil {
		t.Fatalf("an endless figaro's tool cast-minted role %s carrying system.ttl 0", out.(rpc.CastResponse).RoleID)
	}
}

// A lane under an endless holder may cast itself into the holder's seat. Its
// heir must not take the seat's endless lifetime: a seat's ttl only ever
// shortens the holder's.
func TestALaneThatCastsItselfIntoAnEndlessSeatDoesNotHandItsHeirAnEndlessLife(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	holder, _ := b.CreateConversation(outfit)
	applyKeys(t, b, holder, map[string]any{store.SystemTTLKey: "0"})
	seat := ownerSeatFor(t, hs, seatOwner(), holder, "", "0")
	tools := func(fig string) context.Context { return authz.WithToolOf(seatOwner(), fig) }

	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: json.RawMessage(`"48h"`)}, nil)
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: holder, Patch: &patch})
	out, err := hs.Map[rpc.MethodFork](tools(holder), raw)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	lane := out.(rpc.ForkResponse).Alternative
	applyKeys(t, b, lane, map[string]any{form.FanoutMaxChildrenKey: 1})
	cast, _ := json.Marshal(rpc.CastRequest{FormID: seat})
	cast, _ = rpc.WithAria(cast, lane)
	if _, err := hs.Map[rpc.MethodCast](tools(lane), cast); err != nil {
		t.Skipf("the lane may not cast itself into the seat, so there is nothing to hand on: %v", err)
	}

	fr, _ := json.Marshal(rpc.ForkRequest{FigaroID: lane, Seat: seat, Fresh: true, Abdicates: true, RetireTTL: 10 * time.Minute})
	fo, err := hs.Map[rpc.MethodFork](tools(lane), fr)
	if err != nil {
		return
	}
	succ := fo.(rpc.ForkResponse).Alternative
	if got := leaf(t, hs.h, succ, store.SystemTTLKey); got != `"48h"` {
		t.Fatalf("the lane's heir took system.ttl %s, want the lane's own \"48h\"", got)
	}
}
