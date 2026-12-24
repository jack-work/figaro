package angelus_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/hierarchy"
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

// A kill that fails once X is sealed answers with an error, and X is gone all
// the same: what was spooled for X is dropped as after any kill, and nothing of
// F, which lives.
func TestAKillThatFailsAfterItsSealsClearsUpAfterWhoIsGone(t *testing.T) {
	r, _, x, f := strandedFork(t, "")
	dir := t.TempDir()
	r.a.Spool = figaro.NewSpool(dir)
	for _, id := range []string{x, f} {
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	carries := 0
	r.backend.SetDetachCarry(func([]string) error {
		if carries++; carries > 1 {
			return errors.New("the scopes cannot be read")
		}
		return nil
	})
	_, err := killAs(r, rpc.KillRequest{FigaroID: x, Now: true})
	var partly *hierarchy.PartlyGoneError
	if !errors.As(err, &partly) || !slices.Equal(partly.Gone, []string{x}) || len(partly.Spared) != 0 {
		t.Fatalf("the kill: %v, want it to say that X is deleted", err)
	}
	if r.a.Spool.Holds(x) {
		t.Fatal("a prompt still waits for a figaro that is gone")
	}
	if !r.a.Spool.Holds(f) {
		t.Fatal("the prompt of a figaro that lives was dropped")
	}
}
