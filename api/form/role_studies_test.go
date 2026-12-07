package form_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func roleForm(t *testing.T, set map[string]string) form.Snapshot {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range set {
		raw[k] = json.RawMessage(v)
	}
	base := form.Snapshot{}
	return base.Apply(form.Build(base, raw, nil))
}

func TestARoleDeclaresWholeFormsAndKeyListsPerForm(t *testing.T) {
	s := roleForm(t, map[string]string{
		form.RoleStudiesPath("@queue"):  `["queue.**", " queue.** "]`,
		form.RoleStudiesPath("@review"): `null`,
	})
	got, err := form.DeclaredStudies(s)
	if err != nil {
		t.Fatal(err)
	}
	want := []form.DeclaredStudy{{Form: "@queue", Keys: []string{"queue.**"}}, {Form: "@review", Whole: true}}
	if len(got) != 2 || got[0].Form != want[0].Form || !slices.Equal(got[0].Keys, want[0].Keys) || got[0].Whole || got[1].Form != "@review" || !got[1].Whole || got[1].Keys != nil {
		t.Fatalf("declared %+v, want %+v", got, want)
	}
}

func TestAnEmptyKeyListIsNotAWholeFormStudy(t *testing.T) {
	for _, v := range []string{`[]`, `[" "]`, `"queue"`, `{}`, `3`} {
		if err := form.CheckShape(form.RoleStudiesPath("@queue"), json.RawMessage(v)); err == nil {
			t.Errorf("%s accepted as a declared study", v)
		}
	}
	for _, v := range []string{`null`, `["queue.**"]`} {
		if err := form.CheckShape(form.RoleStudiesPath("@queue"), json.RawMessage(v)); err != nil {
			t.Errorf("%s refused: %v", v, err)
		}
	}
}

func TestOnlyTheOwnerDeclaresARolesStudies(t *testing.T) {
	if w := form.WriterOf(form.RoleStudiesPath("@queue")); w != form.WriterOwner {
		t.Errorf("%s is written by %s, want owner", form.RoleStudiesPath("@queue"), w)
	}
}

// Defends against reusing system.studies, the old name of runtime.studies:
// a normalize would move a role's declarations into its own studies.
func TestANormalizeLeavesARolesDeclaredStudiesAlone(t *testing.T) {
	s := roleForm(t, map[string]string{form.RoleStudiesPath("@queue"): `null`})
	if p := form.MigrateRuntimeNames(s); !p.IsIdentity() {
		t.Fatalf("normalize rewrites a role's declared studies: %v", p.Entries())
	}
	if form.HoldsRuntimeLegacy(s) {
		t.Fatal("a role's declared studies read as a legacy runtime key")
	}
	if raw, ok := form.RuntimeGet(s, form.StudiesKey); ok {
		t.Fatalf("a role's declared studies read as the role's own studies: %s", raw)
	}
}
