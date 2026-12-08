package angelus_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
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
	d := boxDoorRigWith(t, guardPolicy, "true")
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
	if byRole.Role == nil || byRole.Role.Holder != seat.FigaroID {
		t.Fatalf("attach to the seat answered role %+v, want holder %s", byRole.Role, seat.FigaroID)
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
	d := boxDoorRigWith(t, guardPolicy, "true")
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
