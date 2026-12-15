package angelus_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/handle"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

func boxAttach(t *testing.T, c *jkrpc.Client, ref string) (rpc.AttachResponse, error) {
	t.Helper()
	var got rpc.AttachResponse
	err := c.Call(context.Background(), rpc.MethodAttach, rpc.AttachRequest{FigaroID: ref}, &got)
	return got, err
}

// A box that may send to a seat but not read it reaches the seat's holder
// through the role: attach answers who holds it and that the box may only
// send, and the prompt lands. Nothing it may not read is shown.
func TestABoxSendsToASeatItMayNotRead(t *testing.T) {
	d := boxEndpointRigWith(t, guardPolicy, "true")
	seat, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	role := mintForm(t, d.grantRig, "", "Seat", seat.FigaroID)
	grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:role:"+role, "send:aria:"+peer.FigaroID)
	c := d.dial(t)

	byID, err := boxAttach(t, c, peer.FigaroID)
	if err != nil || !slices.Equal(byID.May, []rpc.Verb{rpc.VerbSend}) {
		t.Fatalf("the box attaching to an aria it may only send to: %+v %v", byID, err)
	}
	if err := boxOnAria(t, c, rpc.MethodQua, peer.FigaroID, rpc.QuaRequest{Text: "hello"}, nil); err != nil {
		t.Fatalf("the box sending to an aria by its id: %v", err)
	}

	byRole, err := boxAttach(t, c, role)
	if err != nil {
		t.Fatalf("the box attaching to a seat it may send to: %v", err)
	}
	if !slices.Equal(byRole.May, []rpc.Verb{rpc.VerbSend}) {
		t.Fatalf("the box may %v on the seat, want only send", byRole.May)
	}
	held, err := boxAttach(t, c, seat.FigaroID)
	if err != nil {
		t.Fatalf("the box attaching to the seat's holder: %v", err)
	}
	if !slices.Equal(held.May, []rpc.Verb{rpc.VerbSend}) {
		t.Fatalf("the box may %v on the holder, want only send", held.May)
	}
	if err := boxOnAria(t, c, rpc.MethodQua, seat.FigaroID, rpc.QuaRequest{Text: "report"}, nil); err != nil {
		t.Fatalf("the box sending to the seat's holder: %v", err)
	}
	for _, m := range []string{rpc.MethodContext, rpc.MethodForm, rpc.MethodRead} {
		if err := boxOnAria(t, c, m, seat.FigaroID, struct{}{}, nil); err == nil {
			t.Fatalf("%s on the holder answered a box that may only send", m)
		}
		if err := boxOnAria(t, c, m, role, struct{}{}, nil); err == nil {
			t.Fatalf("%s on the seat answered a box that may only send", m)
		}
	}
}

func TestABoxThatMayNotSendToASeatIsRefused(t *testing.T) {
	d := boxEndpointRigWith(t, guardPolicy, "true")
	seat, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	role := mintForm(t, d.grantRig, "", "Seat", seat.FigaroID)
	grantTo(t, d.grantRig, "sandbox:judge@local:box", "read:role:"+role, "send:aria:"+other.FigaroID)
	c := d.dial(t)

	if err := boxOnAria(t, c, rpc.MethodQua, seat.FigaroID, rpc.QuaRequest{Text: "report"}, nil); err == nil || !strings.Contains(err.Error(), "send") {
		t.Fatalf("the box sent to a seat it may only read: %v", err)
	}

	grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:aria:"+other.FigaroID)
	for _, ref := range []string{role, seat.FigaroID} {
		_, err := boxAttach(t, c, ref)
		if err == nil || !strings.HasSuffix(err.Error(), authz.NotFound(rpc.MethodAttach, ref).Error()) {
			t.Fatalf("attach to %s by a stranger is not a plain not-found: %v", ref, err)
		}
	}
	if err := boxOnAria(t, c, rpc.MethodQua, seat.FigaroID, rpc.QuaRequest{Text: "report"}, nil); err == nil || !strings.HasSuffix(err.Error(), authz.NotFound(rpc.MethodQua, seat.FigaroID).Error()) {
		t.Fatalf("a stranger's send is not a plain not-found: %v", err)
	}
}

// A box that may only send to a seat is told nothing of who holds it: attach
// answers no holder and no box, a prompt to the seat's id is delivered by the
// daemon, and a seat that reaches no aria is refused without naming its
// target. A box that may read the seat's form still sees its holder.
func TestABoxSendingToASeatLearnsNotItsHolder(t *testing.T) {
	d := boxEndpointRigWith(t, guardPolicy, `echo "$FIGARO_ARIA"`)
	seat, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	role := mintForm(t, d.grantRig, "", "Seat", seat.FigaroID)
	chain := mintForm(t, d.grantRig, "", "Chain", role)
	grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:role:"+role, "send:role:"+chain)
	c := d.dial(t)

	got, err := boxAttach(t, c, role)
	if err != nil {
		t.Fatalf("the box attaching to a seat it may send to: %v", err)
	}
	if got.Role != nil {
		t.Fatalf("attach told a send-only box who holds the seat: %+v", got.Role)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), seat.FigaroID) || strings.Contains(string(raw), "judge") {
		t.Fatalf("attach reply names the holder or a box: %s", raw)
	}

	if err := boxOnAria(t, c, rpc.MethodQua, role, rpc.QuaRequest{Text: "report"}, nil); err != nil {
		t.Fatalf("the box sending to the seat by its id: %v", err)
	}
	select {
	case out := <-d.p.turns:
		if !strings.Contains(out, seat.FigaroID) {
			t.Fatalf("the prompt to the seat ran on %q, want its holder %s", out, seat.FigaroID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt to the seat reached no holder")
	}

	if got, err := boxAttach(t, c, chain); err != nil && strings.Contains(err.Error(), role) {
		t.Fatalf("attach to a chained seat names its target: %v", err)
	} else if raw, _ := json.Marshal(got); strings.Contains(string(raw), role) {
		t.Fatalf("attach to a chained seat names its target: %s", raw)
	}
	if err := boxOnAria(t, c, rpc.MethodQua, chain, rpc.QuaRequest{Text: "report"}, nil); err == nil || strings.Contains(err.Error(), role) {
		t.Fatalf("a send to a chained seat was not refused, or named its target: %v", err)
	}

	grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:role:"+role, "read:aria:"+role)
	if got, err := boxAttach(t, c, role); err != nil || got.Role == nil || got.Role.Holder != seat.FigaroID {
		t.Fatalf("a box that may read the seat's form is not told its holder: %+v %v", got.Role, err)
	}
}

// A grant that names a seat's form but not its holder lets the daemon resolve
// the seat and nothing more: the send is refused, naming only the seat.
func TestASendGrantOnASeatsFormIsRefusedWithoutNamingItsHolder(t *testing.T) {
	d := boxEndpointRigWith(t, guardPolicy, "true")
	seat, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	role := mintForm(t, d.grantRig, "", "Seat", seat.FigaroID)
	grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:aria:"+role)
	c := d.dial(t)

	err = boxOnAria(t, c, rpc.MethodQua, role, rpc.QuaRequest{Text: "report"}, nil)
	if err == nil {
		t.Fatal("a send granted on the seat's form only reached its holder")
	}
	if strings.Contains(err.Error(), seat.FigaroID) || !strings.Contains(err.Error(), role) {
		t.Fatalf("the refusal names the holder, or not the seat: %v", err)
	}
}

// A seat whose holder takes no prompt refuses a send without naming the
// holder to a box that may only send; a box that may read the seat's form
// is told which holder and why.
func TestASeatWhoseHolderTakesNoPromptNamesItOnlyToAReader(t *testing.T) {
	d := boxEndpointRigWith(t, guardPolicy, "true")
	const missing = "0123456789abcdef0123456789abcdef"
	for name, holderOf := range map[string]func() string{
		"reaped":  func() string { return d.stoppedSeat(t, func(m *store.AriaMeta) { m.ReapedAtMS = 1 }) },
		"retired": func() string { return d.stoppedSeat(t, func(m *store.AriaMeta) { m.RetiredAtMS = 1 }) },
		"missing": func() string { return missing },
	} {
		holder := holderOf()
		role := mintForm(t, d.grantRig, "", "Seat", holder)

		grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:role:"+role)
		c := d.dial(t)
		err := boxOnAria(t, c, rpc.MethodQua, role, rpc.QuaRequest{Text: "report"}, nil)
		if err == nil {
			t.Fatalf("%s: the send went through", name)
		}
		if strings.Contains(err.Error(), holder) || strings.Contains(err.Error(), handle.Words(holder, handle.MinWords)) || !strings.Contains(err.Error(), "role "+role+" reaches no aria") {
			t.Fatalf("%s: a send-only box was told %v", name, err)
		}

		grantTo(t, d.grantRig, "sandbox:judge@local:box", "send:role:"+role, "read:aria:"+role)
		if err := boxOnAria(t, c, rpc.MethodQua, role, rpc.QuaRequest{Text: "report"}, nil); err == nil || !strings.Contains(err.Error(), holder) {
			t.Fatalf("%s: a box that may read the seat is not told its holder: %v", name, err)
		}
	}
}

func (d endpointRig) stoppedSeat(t *testing.T, mark func(*store.AriaMeta)) string {
	t.Helper()
	seat, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.backend.UpdateMeta(seat.FigaroID, mark); err != nil {
		t.Fatal(err)
	}
	return seat.FigaroID
}
