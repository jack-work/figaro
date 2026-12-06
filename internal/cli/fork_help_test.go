package cli

import (
	"strings"
	"testing"
)

func TestForkHelpNamesTheBirthPatchFlags(t *testing.T) {
	cmd, ok := buildRouter("figaro", nil).Command("fork")
	if !ok {
		t.Fatal("fork is not registered")
	}
	for _, f := range []string{"-O", "-S", "-D"} {
		if !strings.Contains(cmd.Usage, f) {
			t.Errorf("fork usage %q omits %s", cmd.Usage, f)
		}
	}
	for _, want := range []string{"-S/--set", "-D/--delete", "system.child_policy"} {
		if !strings.Contains(cmd.Long, want) {
			t.Errorf("fork help does not say %q", want)
		}
	}
}
