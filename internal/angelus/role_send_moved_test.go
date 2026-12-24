package angelus

import (
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// A send through a role goes where the role's holder is. After the holder
// moves to another node, the role form stays behind on this node with its
// target unchanged: the send must follow the holder's move record, exactly
// as a send to the holder's own id does, instead of answering "not found".
func TestASendThroughARoleFollowsItsMovedHolder(t *testing.T) {
	r := newFateRig(t)
	role := mintRoleFor(t, r.hs, r.target)
	token := r.depart(r.target)
	r.dropLocalCopy(r.target)
	if err := r.h.angelus.Backend.(*store.XwalBackend).Moves().Settle(token); err != nil {
		t.Fatal(err)
	}

	direct := r.call(r.owner, rpc.MethodQua, map[string]any{"figaro_id": r.target, "text": "report"})
	if direct == nil || !strings.Contains(direct.Error(), "moved to node "+fateNode) {
		t.Fatalf("control: a send to the holder's id must follow its move: %v", direct)
	}

	viaRole := r.call(r.owner, rpc.MethodQua, map[string]any{"figaro_id": role, "text": "report"})
	if viaRole == nil || !strings.Contains(viaRole.Error(), "moved to node "+fateNode) {
		t.Fatalf("a send through the role must follow its holder's move, as a send by id does: %v", viaRole)
	}
}

// The control the fix must not change: a role whose holder lives here still
// delivers here.
func TestASendThroughARoleWithALocalHolderStaysLocal(t *testing.T) {
	r := newFateRig(t)
	role := mintRoleFor(t, r.hs, r.target)
	err := r.call(r.owner, rpc.MethodQua, map[string]any{"figaro_id": role, "text": "report"})
	if err != nil && strings.Contains(err.Error(), "moved to node") {
		t.Fatalf("a local holder must not be routed elsewhere: %v", err)
	}
}
