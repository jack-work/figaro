package angelus

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

type studyRig struct {
	hs     *Handlers
	b      *store.XwalBackend
	outfit string
}

func newStudyRig(t testing.TB) studyRig {
	t.Helper()
	hs, b, outfit := demoteHandlers(t)
	return studyRig{hs: hs, b: b, outfit: outfit}
}

func (r studyRig) figaro(t testing.TB) string {
	t.Helper()
	id, err := r.b.CreateConversation(r.outfit)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r studyRig) form(t testing.TB, set map[string]json.RawMessage) string {
	t.Helper()
	id, _, err := r.b.CreateForm("", form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r studyRig) queue(t testing.TB) string {
	t.Helper()
	return r.form(t, map[string]json.RawMessage{"queue.a": json.RawMessage(`"x"`), "other": json.RawMessage(`"y"`)})
}

func (r studyRig) role(t testing.TB, declared map[string]string) string {
	t.Helper()
	set := map[string]json.RawMessage{"name": json.RawMessage(`"seat"`)}
	for f, v := range declared {
		set[form.RoleStudiesPath(f)] = json.RawMessage(v)
	}
	return r.form(t, set)
}

func (r studyRig) cast(t testing.TB, holder, role string) rpc.CastResponse {
	t.Helper()
	body, _ := json.Marshal(rpc.CastRequest{FormID: role})
	raw, err := rpc.WithAria(body, holder)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.hs.Map[rpc.MethodCast](inProcess(context.Background()), raw)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := out.(rpc.CastResponse)
	if !ok {
		t.Fatalf("cast answered %T", out)
	}
	return res
}

func (r studyRig) studyByHand(t testing.TB, holder, f string, keys ...string) {
	t.Helper()
	if _, err := r.hs.h.studyForHub(holder, f, keys, false); err != nil {
		t.Fatal(err)
	}
}

func (r studyRig) studies(t testing.TB, holder string) []string {
	t.Helper()
	snap, err := r.b.FormState(holder)
	if err != nil {
		t.Fatal(err)
	}
	return form.Studies(snap)
}

func (r studyRig) globs(t testing.TB, holder, f string) []string {
	t.Helper()
	snap, err := r.b.FormState(holder)
	if err != nil {
		t.Fatal(err)
	}
	return form.StudyGlobs(snap, f)
}

func (r studyRig) point(t testing.TB, role, holder string) {
	t.Helper()
	raw, _ := json.Marshal(holder)
	if _, err := r.b.ApplyForm(role, form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": raw}, nil)); err != nil {
		t.Fatal(err)
	}
}

func TestACastAppliesEveryStudyTheRoleDeclares(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	q, rev := r.queue(t), r.queue(t)
	role := r.role(t, map[string]string{q: `["queue.**"]`, rev: `null`})

	res := r.cast(t, holder, role)

	got := r.studies(t, holder)
	for _, f := range []string{role, q, rev} {
		if !slices.Contains(got, f) {
			t.Fatalf("holder studies %v, want %s among them", got, f)
		}
	}
	if g := r.globs(t, holder, q); !slices.Equal(g, []string{"queue.**"}) {
		t.Errorf("study of %s carries globs %v, want [queue.**]", q, g)
	}
	if g := r.globs(t, holder, rev); !slices.Equal(g, []string{form.WholeFormGlob}) {
		t.Errorf("a whole-form declaration studied with globs %v", g)
	}
	if !slices.Equal(slices.Sorted(slices.Values(res.RoleStudies)), slices.Sorted(slices.Values([]string{q, rev}))) {
		t.Errorf("cast reports role studies %v, want %s and %s", res.RoleStudies, q, rev)
	}
}

func TestACastOfARoleThatDeclaresNothingStudiesOnlyTheRole(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	role := r.role(t, nil)

	res := r.cast(t, holder, role)

	if got := r.studies(t, holder); !slices.Equal(got, []string{role}) {
		t.Fatalf("holder studies %v, want only %s", got, role)
	}
	if len(res.RoleStudies) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("cast reports %v, warnings %v", res.RoleStudies, res.Warnings)
	}
}

func TestADeclaredStudyOfAMissingFormIsNamedAndTheCastLands(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	q := r.queue(t)
	missing := "@00000000000000000000000000000000"
	role := r.role(t, map[string]string{q: `null`, missing: `null`})

	res := r.cast(t, holder, role)

	if !res.Patched {
		t.Fatal("the cast did not land")
	}
	if !slices.Contains(r.studies(t, holder), q) {
		t.Fatal("the readable declared study was not taken")
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], missing) {
		t.Fatalf("warnings %v, want one naming %s", res.Warnings, missing)
	}
}

func TestACastWidensAStudyTheHolderAlreadyHasAndKeepsItsOwnGlobs(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	q := r.queue(t)
	r.studyByHand(t, holder, q, "other")
	role := r.role(t, map[string]string{q: `["queue.**"]`})

	res := r.cast(t, holder, role)

	if g := r.globs(t, holder, q); !slices.Equal(g, []string{"other", "queue.**"}) {
		t.Fatalf("globs %v, want the holder's own and the role's", g)
	}
	if slices.Contains(res.RoleStudies, q) {
		t.Fatalf("the cast reports %s as added though the holder already studied it", q)
	}
}

func TestTwoRolesOnOneFormLeaveBothRolesGlobs(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	q := r.queue(t)
	a := r.role(t, map[string]string{q: `["queue.a"]`})
	b := r.role(t, map[string]string{q: `["other"]`})

	r.cast(t, holder, a)
	r.cast(t, holder, b)

	if g := r.globs(t, holder, q); !slices.Equal(g, []string{"other", "queue.a"}) {
		t.Fatalf("globs %v, want both roles'", g)
	}
}

func TestTwoRolesAppliedToOneHolderAtOnceLeaveBothGlobs(t *testing.T) {
	for i := 0; i < 20; i++ {
		r := newStudyRig(t)
		holder := r.figaro(t)
		q := r.queue(t)
		a := r.role(t, map[string]string{q: `["queue.a"]`})
		b := r.role(t, map[string]string{q: `["other"]`})
		var wg sync.WaitGroup
		for _, role := range []string{a, b} {
			wg.Add(1)
			go func(role string) {
				defer wg.Done()
				if _, ws := r.hs.h.applyRoleStudies(context.Background(), role, holder); len(ws) > 0 {
					t.Errorf("warnings %v", ws)
				}
			}(role)
		}
		wg.Wait()
		if g := r.globs(t, holder, q); !slices.Equal(g, []string{"other", "queue.a"}) {
			t.Fatalf("round %d: globs %v, want both roles'", i, g)
		}
	}
}

func TestARoleThatMovesAwayLeavesItsStudiesWithTheOldHolder(t *testing.T) {
	r := newStudyRig(t)
	old, next := r.figaro(t), r.figaro(t)
	q := r.queue(t)
	role := r.role(t, map[string]string{q: `["queue.**"]`})
	r.cast(t, old, role)

	r.cast(t, next, role)

	if !slices.Contains(r.studies(t, old), q) {
		t.Fatalf("the old holder stopped studying %s when the role moved away", q)
	}
	if g := r.globs(t, old, q); !slices.Equal(g, []string{"queue.**"}) {
		t.Fatalf("the old holder's study changed globs to %v", g)
	}
	if !slices.Contains(r.studies(t, next), q) {
		t.Fatal("the new holder did not take the role's study")
	}
}

func TestASuccessorTakesTheRolesStudiesAndThePredecessorKeepsThem(t *testing.T) {
	r := newStudyRig(t)
	pred, succ := r.figaro(t), r.figaro(t)
	q := r.queue(t)
	role := r.role(t, map[string]string{q: `null`})
	r.cast(t, pred, role)

	if err := r.hs.h.castSuccessor(context.Background(), succ, role); err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(r.studies(t, pred), q) {
		t.Fatal("the predecessor stopped studying the role's form")
	}
	if !slices.Contains(r.studies(t, succ), q) {
		t.Fatal("the successor did not take the role's study")
	}
}

func TestAForkSuccessorKeepsOneStudyWithTheRolesGlobs(t *testing.T) {
	r := newStudyRig(t)
	pred := r.figaro(t)
	q := r.queue(t)
	role := r.role(t, map[string]string{q: `["queue.**"]`})
	r.cast(t, pred, role)
	_, succ, err := r.b.Fork(pred)
	if err != nil {
		t.Fatal(err)
	}

	if err := r.hs.h.castSuccessor(context.Background(), succ, role); err != nil {
		t.Fatal(err)
	}

	if g := r.globs(t, succ, q); !slices.Equal(g, []string{"queue.**"}) {
		t.Fatalf("the fork successor's globs %v", g)
	}
}

func TestAHandEditOfTargetAndALaterTemplateEditChangeNoStudies(t *testing.T) {
	r := newStudyRig(t)
	holder, other := r.figaro(t), r.figaro(t)
	q, later := r.queue(t), r.queue(t)
	role := r.role(t, map[string]string{q: `null`})
	r.cast(t, holder, role)

	if _, err := r.b.ApplyForm(role, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.RoleStudiesPath(later): json.RawMessage(`null`)}, nil)); err != nil {
		t.Fatal(err)
	}
	r.point(t, role, other)

	if got := r.studies(t, holder); !slices.Contains(got, q) || slices.Contains(got, later) {
		t.Fatalf("holder studies %v after a template edit and a hand retarget", got)
	}
	if got := r.studies(t, other); slices.Contains(got, q) || slices.Contains(got, later) {
		t.Fatalf("a hand retarget applied studies to %s: %v", other, got)
	}
}

func TestTheDaemonSaysItAppliesRoleStudies(t *testing.T) {
	if !slices.Contains(daemonCapabilities, rpc.CapRoleStudies) {
		t.Fatalf("hello does not advertise %s: a new CLI would warn that every cast's role studies went unapplied", rpc.CapRoleStudies)
	}
}

func TestACastWritesTheHoldersFormOnceForAllTheRolesStudies(t *testing.T) {
	r := newStudyRig(t)
	holder := r.figaro(t)
	declared := map[string]string{}
	for i := 0; i < 4; i++ {
		declared[r.queue(t)] = `["queue.**"]`
	}
	role := r.role(t, declared)
	r.cast(t, holder, r.role(t, nil))
	before, err := r.b.FormVersion(holder)
	if err != nil {
		t.Fatal(err)
	}

	res := r.cast(t, holder, role)

	after, err := r.b.FormVersion(holder)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.RoleStudies) != 4 {
		t.Fatalf("cast added %v, want the four declared forms", res.RoleStudies)
	}
	if writes := after - before; writes > 2 {
		t.Fatalf("the holder's form took %d writes for one cast: one for the role and one for all its studies is the most", writes)
	}
}

func TestASuccessionCastRacingAGoingFormReappliesTheStudyWhenTheMarkClears(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "role_studies_going.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Cases []struct {
			Name           string `json:"name"`
			LongWait       bool   `json:"longWait"`
			Delete         bool   `json:"delete"`
			Restart        bool   `json:"restart"`
			WantStudied    bool   `json:"wantStudied"`
			WantUnresolved bool   `json:"wantUnresolved"`
			Recast         bool   `json:"recast"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			r := newStudyRig(t)
			pred, succ := r.figaro(t), r.figaro(t)
			q := r.queue(t)
			role := r.role(t, map[string]string{q: `null`})
			r.cast(t, pred, role)
			reapplied := make(chan []string, 4)
			r.hs.h.studyReapplied = func(_, _ string, _, warnings []string) { reapplied <- warnings }
			release := r.b.HoldGoing([]string{q})
			if err := r.hs.h.castSuccessor(context.Background(), succ, role); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(r.studies(t, succ), q) {
				t.Fatal("the successor took a study of a form that was going")
			}
			snap, err := r.b.FormState(succ)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := snap.Get("runtime.role_studies_pending." + q); !ok {
				t.Fatal("the holder's form does not record the study waiting for the form to settle")
			}
			if c.LongWait {
				select {
				case <-reapplied:
					t.Fatal("the study was reapplied while the form was still going")
				case <-time.After(300 * time.Millisecond):
				}
				r.hs.h.reapplyPending(q)
				select {
				case <-reapplied:
					t.Fatal("a reapply that found the form going again settled the study")
				default:
				}
				if again, err := r.b.FormState(succ); err != nil {
					t.Fatal(err)
				} else if _, ok := again.Get("runtime.role_studies_pending." + q); !ok {
					t.Fatal("a reapply that found the form going again dropped the pending record")
				}
			}
			if c.Delete {
				if err := hierarchytest.Of(r.b).Remove(q, false); err != nil {
					t.Fatal(err)
				}
			}
			if c.Restart {
				r.b.SetGoingCleared(nil)
				release()
				r.hs.h.reapplyStudiesWhenGoingClears()
				r.hs.ResumePendingStudies()
			} else {
				release()
			}
			select {
			case <-reapplied:
			case <-time.After(5 * time.Second):
				t.Fatal("the study was never reapplied once the form settled")
			}
			if got := slices.Contains(r.studies(t, succ), q); got != c.WantStudied {
				t.Fatalf("successor studies %s: %v, want %v", q, got, c.WantStudied)
			}
			snap, err = r.b.FormState(succ)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := snap.Get("runtime.role_studies_pending." + q); ok {
				t.Fatal("the pending study is still recorded after it was resolved")
			}
			why, unresolved := snap.Get("runtime.role_studies_unresolved." + q)
			if unresolved != c.WantUnresolved || (unresolved && !strings.Contains(string(why), q)) {
				t.Fatalf("unresolved key %s (%v), want %v naming %s", why, unresolved, c.WantUnresolved, q)
			}
			if c.Recast {
				r.hs.h.applyRoleStudiesOnce(context.Background(), role, succ)
				kept, err := r.b.FormState(succ)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := kept.Get("runtime.role_studies_unresolved." + q); !ok {
					t.Fatal("a reapply the daemon ran dropped the unresolved study before the holder could read it")
				}
				r.hs.h.castRoleStudies(context.Background(), succ, rpc.CastResponse{RoleID: role, Patched: true})
				again, err := r.b.FormState(succ)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := again.Get("runtime.role_studies_unresolved." + q); ok {
					t.Fatal("the unresolved study is still on the holder's form after the holder's next cast")
				}
			}
		})
	}
}

func TestACastThatTookPartOfItsStudiesNamesOnlyWhatItDidNotTake(t *testing.T) {
	r := newStudyRig(t)
	holder, taken, held := r.figaro(t), r.queue(t), r.queue(t)
	role := r.role(t, map[string]string{taken: `null`, held: `null`})
	release := r.b.HoldGoing([]string{held})
	res := r.cast(t, holder, role)
	release()
	if !slices.Contains(res.RoleStudies, taken) || slices.Contains(res.RoleStudies, held) {
		t.Fatalf("the cast says it took %v, want only %s", res.RoleStudies, taken)
	}
	said := strings.Join(res.Warnings, "\n")
	if !strings.Contains(said, held) || strings.Contains(said, taken) {
		t.Fatalf("the warning names more or less than %s:\n%s", held, said)
	}
}
