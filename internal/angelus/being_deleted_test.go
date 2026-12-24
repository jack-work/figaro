package angelus_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// A delete that stopped after a seal leaves a figaro that is still drawn and
// still readable until the next pass. It goes then, so until then nobody wakes
// it, casts it, points a role at it, forks it or puts anything under it.
func TestAFigaroSealedForItsDeleteIsTreatedAsGone(t *testing.T) {
	r, p, x, f := strandedFork(t, "")
	role, _, err := r.backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"a-role"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.backend.ApplyFormPrivileged(x, form.Build(form.Snapshot{}, map[string]json.RawMessage{
		store.TombstoneKey: json.RawMessage(`"deleted"`), store.TombstoneHuskKey: json.RawMessage(`false`),
	}, nil)); err != nil {
		t.Fatal(err)
	}
	target := form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": json.RawMessage(`"` + x + `"`)}, nil)
	for what, do := range map[string]func() error{
		"a prompt": func() error {
			_, err := r.h[rpc.MethodQua](asOwner(), withAria(t, x, rpc.QuaRequest{Text: "hi"}))
			return err
		},
		"a cast": func() error {
			_, err := r.h[rpc.MethodCast](asOwner(), withAria(t, x, rpc.CastRequest{FormID: role}))
			return err
		},
		"a role pointed at it": func() error {
			_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, role, rpc.SetRequest{Patch: target}))
			return err
		},
		"a fork": func() error {
			_, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: x})
			return err
		},
		"a figaro placed under it": func() error {
			return setTopology(t, r, asOwner(), map[string]string{f: x})
		},
	} {
		if err := do(); err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Errorf("%s: %v, want it refused as being deleted", what, err)
		}
	}
	if snap, err := r.backend.FormState(role); err != nil {
		t.Fatal(err)
	} else if v := snap.Lookup("target-aria"); v != nil {
		t.Errorf("the role points at %s", *v)
	}
	if n, _ := r.backend.Node(f); n.Present != p {
		t.Errorf("F is drawn under %s, want %s", n.Present, p)
	}
	r.backend.ReconcileStudyIndex()
	if n := r.backend.CollectHusks(); n != 1 {
		t.Fatalf("the pass collected %d, want X", n)
	}
	requireStillNarrow(t, r, f, "after the pass")
}
