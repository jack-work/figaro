package angelus_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func goneOrHusk(r grantRig, id string) bool { return absent(r, id) || r.backend.Buried(id) }

// studiedHusk kills C while W studies it: C stays for W, buried, and nobody
// but the store knows that it is still drawn under X.
func studiedHusk(t *testing.T, r grantRig, w, c string) {
	t.Helper()
	if _, err := r.backend.StudyForm(w, c, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := killAs(r, rpc.KillRequest{FigaroID: c, Now: true}); err != nil {
		t.Fatal(err)
	}
}

// huskInDoubt kills C while the store does not know who studies what: a fork
// whose studies cannot be read puts every source in doubt until a pass.
func huskInDoubt(t *testing.T, r grantRig, w, c string) {
	t.Helper()
	unread := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.StudyKeysKey: json.RawMessage(`7`)}, nil)
	if _, err := r.backend.ApplyFormPrivileged(w, unread); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.backend.Fork(w); err != nil {
		t.Fatal(err)
	}
	if !r.backend.StudiersInDoubt() {
		t.Fatal("control: nothing is in doubt")
	}
	if _, err := killAs(r, rpc.KillRequest{FigaroID: c, Now: true}); err != nil {
		t.Fatal(err)
	}
}

// A husk lies in the set a delete of its parent takes, but it is no figaro
// anybody can still act on: it is no child that has to be named, it has no
// sandbox to read and no lifetime to mark. Whoever judges the set passes over
// it, or the parent stands for as long as somebody studies the dead child.
func TestAFigaroWithAHuskUnderItIsKilledLikeOneWithNothing(t *testing.T) {
	husks := []struct {
		name    string
		make    func(t *testing.T, r grantRig, w, c string)
		studied bool
	}{
		{"studied", studiedHusk, true},
		{"kept in doubt", huskInDoubt, false},
	}
	ways := []struct {
		name string
		take func(t *testing.T, r grantRig, x string)
	}{
		{"kill --now", func(t *testing.T, r grantRig, x string) {
			if _, err := killAs(r, rpc.KillRequest{FigaroID: x, Now: true}); err != nil {
				t.Fatalf("kill: %v", err)
			}
		}},
		{"kill -r --now", func(t *testing.T, r grantRig, x string) {
			if _, err := killAs(r, rpc.KillRequest{FigaroID: x, Recursive: true, Now: true}); err != nil {
				t.Fatalf("kill -r: %v", err)
			}
		}},
		{"a kill with a grace, then its purge", func(t *testing.T, r grantRig, x string) {
			if _, err := killAs(r, rpc.KillRequest{FigaroID: x, GraceMS: time.Hour.Milliseconds()}); err != nil {
				t.Fatalf("kill with a grace: %v", err)
			}
			if !reapedIn(t, r, x) {
				t.Fatal("the kill did not reap X")
			}
			purgeDue(t, r, x)
		}},
		{"a kill -r with a grace, then its purge", func(t *testing.T, r grantRig, x string) {
			if _, err := killAs(r, rpc.KillRequest{FigaroID: x, Recursive: true, GraceMS: time.Hour.Milliseconds()}); err != nil {
				t.Fatalf("kill -r with a grace: %v", err)
			}
			if !reapedIn(t, r, x) {
				t.Fatal("the kill did not reap X")
			}
			purgeDue(t, r, x)
		}},
		{"a spent ttl, then its purge", func(t *testing.T, r grantRig, x string) {
			age(t, r.a, x, 72*time.Hour, 48*time.Hour, map[string]string{"system.keepalive": "0"})
			r.a.SweepLifetimesNow()
			if !reapedIn(t, r, x) {
				t.Fatal("the sweep did not reap X")
			}
			purgeDue(t, r, x)
		}},
	}
	for _, husk := range husks {
		for _, way := range ways {
			t.Run(husk.name+", "+way.name, func(t *testing.T) {
				r, p, x, c := guardChain(t)
				w := ariasFork(t, r, p)
				husk.make(t, r, w, c)
				if !r.backend.IsHusk(c) || goneOrHusk(r, x) {
					t.Fatalf("control: C is a husk %v, X is gone %v", r.backend.IsHusk(c), goneOrHusk(r, x))
				}
				way.take(t, r, x)
				if !goneOrHusk(r, x) {
					t.Fatal("X still stands above its dead child")
				}
				for _, id := range []string{p, w} {
					if goneOrHusk(r, id) || reapedIn(t, r, id) {
						t.Fatalf("the kill of X took %s", id)
					}
				}
				if husk.studied {
					if _, err := r.backend.Studied(c); err != nil {
						t.Fatalf("W cannot read what it studies any more: %v", err)
					}
					r.backend.ReconcileStudyIndex()
					r.backend.CollectHusks()
					if _, err := r.backend.Studied(c); err != nil {
						t.Fatalf("a pass took the husk from its studier: %v", err)
					}
					if _, err := r.backend.DropForm(w, c); err != nil {
						t.Fatal(err)
					}
					if err := r.backend.SettleDroppedStudy(w, c); err != nil {
						t.Fatal(err)
					}
				}
				r.backend.ReconcileStudyIndex()
				r.backend.CollectHusks()
				for _, id := range []string{x, c} {
					if !absent(r, id) {
						t.Fatalf("%s stays in the store when nobody studies it", id)
					}
				}
			})
		}
	}
}

func killAs(r grantRig, req rpc.KillRequest) (rpc.KillResponse, error) {
	out, err := r.call(asOwner(), rpc.MethodKill, req)
	if err != nil {
		return rpc.KillResponse{}, err
	}
	return out.(rpc.KillResponse), nil
}

func absent(r grantRig, id string) bool {
	_, ok := r.backend.Node(id)
	return !ok
}

func reapedIn(t *testing.T, r grantRig, id string) bool {
	t.Helper()
	meta, err := r.backend.Meta(id)
	if err != nil {
		t.Fatal(err)
	}
	return meta != nil && meta.ReapedAtMS > 0
}

func scopesOf(t *testing.T, r grantRig, id string) string {
	t.Helper()
	snap, err := r.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := snap.Get(form.ScopesKey)
	return string(raw)
}

func narrow(t *testing.T, r grantRig, id string, scopes ...string) {
	t.Helper()
	raw, _ := json.Marshal(scopes)
	if _, err := r.backend.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ScopesKey: raw}, nil)); err != nil {
		t.Fatal(err)
	}
}

func TestAKillOfAFigaroWithChildrenNamesBothWaysOut(t *testing.T) {
	for _, now := range []bool{false, true} {
		r, _, x, c := guardChain(t)
		_, err := killAs(r, rpc.KillRequest{FigaroID: x, Now: now})
		if err == nil || !strings.Contains(err.Error(), "kill -r") || !strings.Contains(err.Error(), "--keep-children") {
			t.Fatalf("now=%v: kill of X with C under it = %v, want a refusal naming -r and --keep-children", now, err)
		}
		if absent(r, x) || absent(r, c) || reapedIn(t, r, x) || reapedIn(t, r, c) {
			t.Fatalf("now=%v: a refused kill took something", now)
		}
	}
}

func TestKillRTakesEverythingDrawnUnderIt(t *testing.T) {
	r, p, x, c := guardChain(t)
	g := ariasFork(t, r, c)
	if _, err := killAs(r, rpc.KillRequest{FigaroID: x, Recursive: true, Now: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{x, c, g} {
		if !absent(r, id) {
			t.Fatalf("kill -r X left %s", id)
		}
	}
	if absent(r, p) {
		t.Fatal("kill -r X took its parent")
	}
}

func TestKeepChildrenLiftsTheChildrenToTheParent(t *testing.T) {
	for _, now := range []bool{false, true} {
		r, p, x, c := guardChain(t)
		d := ariasFork(t, r, x)
		g := ariasFork(t, r, c)
		resp, err := killAs(r, rpc.KillRequest{FigaroID: x, KeepChildren: true, Now: now})
		if err != nil {
			t.Fatalf("now=%v: %v", now, err)
		}
		if lifted := slices.Sorted(slices.Values(resp.Lifted)); !slices.Equal(lifted, slices.Sorted(slices.Values([]string{c, d}))) {
			t.Fatalf("now=%v: lifted %v, want C and D", now, resp.Lifted)
		}
		if now && !absent(r, x) || !now && !reapedIn(t, r, x) {
			t.Fatalf("now=%v: X survived its kill", now)
		}
		for _, kid := range []string{c, d} {
			if absent(r, kid) || reapedIn(t, r, kid) {
				t.Fatalf("now=%v: --keep-children took %s", now, kid)
			}
			if up := presentedUnder(t, r, kid); up != p {
				t.Fatalf("now=%v: %s is drawn under %q, want P %s", now, kid, up, p)
			}
		}
		if absent(r, g) || presentedUnder(t, r, g) != c {
			t.Fatalf("now=%v: the grandchild did not stay under C", now)
		}
	}
}

func TestKeepChildrenAtTheTopLiftsToTheTop(t *testing.T) {
	r, p, x, c := guardChain(t)
	top := presentedUnder(t, r, p)
	if _, err := killAs(r, rpc.KillRequest{FigaroID: p, KeepChildren: true, Now: true}); err != nil {
		t.Fatal(err)
	}
	if !absent(r, p) {
		t.Fatal("P survived its kill")
	}
	if up := presentedUnder(t, r, x); up != top {
		t.Fatalf("X is drawn under %q, want the top %q", up, top)
	}
	if up := presentedUnder(t, r, c); up != x {
		t.Fatalf("C left X for %q", up)
	}
}

// P4: C is narrowed only by X. Lifted out from under X, it keeps that
// narrowing in its own scopes.
func TestALiftedChildKeepsTheNarrowingItInheritedThroughTheKilledFigaro(t *testing.T) {
	for _, now := range []bool{false, true} {
		r, _, x, c := guardChain(t)
		narrow(t, r, x, "read:*", "kill:*")
		before, _, _ := r.a.Policies.Effective(c)
		if before.String() != "read:*, kill:*" {
			t.Fatalf("control: C holds %s through X", before)
		}
		if _, err := killAs(r, rpc.KillRequest{FigaroID: x, KeepChildren: true, Now: now}); err != nil {
			t.Fatal(err)
		}
		if !now {
			if eff, _, _ := r.a.Policies.Effective(c); eff.String() != before.String() {
				t.Fatalf("reaped: C widened from %s to %s", before, eff)
			}
			purgeDue(t, r, x)
		}
		if got := scopesOf(t, r, c); got != `["read:*","kill:*"]` {
			t.Fatalf("now=%v: C carries %s, want X's narrowing", now, got)
		}
		after, _, _ := r.a.Policies.Effective(c)
		if after.String() != before.String() {
			t.Fatalf("now=%v: C widened from %s to %s", now, before, after)
		}
	}
}

func TestARefusedLiftRefusesTheWholeKill(t *testing.T) {
	cases := []struct {
		name   string
		grants []string
		want   string
	}{
		{"no adopt on the receiving parent", []string{"read:*", "kill:aria:X", "kill:aria:C"}, "receiving parent P"},
		{"no kill on the child", []string{"read:*", "kill:aria:X", "adopt:*"}, "kill on aria:C"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, p, x, c := guardChain(t)
			narrow(t, r, x, "read:*")
			var grants []string
			for _, g := range tc.grants {
				grants = append(grants, strings.NewReplacer("aria:X", "aria:"+x, "aria:C", "aria:"+c).Replace(g))
			}
			grantTo(t, r, "user:mallory", grants...)
			want := strings.NewReplacer(" P", " "+p, "aria:C", "aria:"+c).Replace(tc.want)
			for _, now := range []bool{false, true} {
				_, err := r.call(mallory(), rpc.MethodKill, rpc.KillRequest{FigaroID: x, KeepChildren: true, Now: now})
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("now=%v: mallory's --keep-children = %v, want refused: %s", now, err, want)
				}
				if absent(r, x) || reapedIn(t, r, x) || presentedUnder(t, r, c) != x {
					t.Fatalf("now=%v: a refused lift left the kill half done", now)
				}
			}
			grantTo(t, r, "user:mallory", "read:*", "kill:aria:"+x, "kill:aria:"+c, "adopt:*")
			if _, err := r.call(mallory(), rpc.MethodKill, rpc.KillRequest{FigaroID: x, KeepChildren: true, Now: true}); err != nil {
				t.Fatalf("control: with kill on both and adopt: %v", err)
			}
			if presentedUnder(t, r, c) != p {
				t.Fatal("control: C was not lifted")
			}
		})
	}
}

func TestKeepChildrenWithRIsRefused(t *testing.T) {
	r, _, x, c := guardChain(t)
	_, err := killAs(r, rpc.KillRequest{FigaroID: x, Recursive: true, KeepChildren: true, GraceMS: time.Hour.Milliseconds()})
	if err == nil || !strings.Contains(err.Error(), "--keep-children") {
		t.Fatalf("-r with --keep-children = %v, want refused", err)
	}
	if absent(r, x) || absent(r, c) || reapedIn(t, r, x) {
		t.Fatal("a refused kill took something")
	}
}
