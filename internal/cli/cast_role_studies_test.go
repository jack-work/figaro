package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func TestAnOldDaemonsCastNamesTheRoleStudiesItDidNotApply(t *testing.T) {
	base := form.Snapshot{}
	role := base.Apply(form.Build(base, map[string]json.RawMessage{
		form.RoleStudiesPath("@a"): json.RawMessage(`null`),
		form.RoleStudiesPath("@b"): json.RawMessage(`["queue.**"]`),
	}, nil))
	got := unappliedRoleStudies("@role", role)
	if len(got) != 1 || !strings.Contains(got[0], "2 studies") || !strings.Contains(got[0], "predates role studies") {
		t.Fatalf("warning %v", got)
	}
	if got := unappliedRoleStudies("@role", form.Snapshot{}); got != nil {
		t.Fatalf("a role that declares nothing warned %v", got)
	}
}
