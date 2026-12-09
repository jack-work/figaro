package provider

import (
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func TestAStudiedFormThatLeftIsForgottenSoItsReturnStartsWhole(t *testing.T) {
	d := NewDeriver(nil, nil)
	d.Skip(arialog.Entry[message.Message]{LT: 1, StudyVersions: map[string]uint64{"@f": 40}})
	if d.lastStudy["@f"] != 40 {
		t.Fatalf("the fixture's cursor is %d", d.lastStudy["@f"])
	}
	d.Skip(arialog.Entry[message.Message]{LT: 2, StudyGone: []string{"@f"}})
	if v, ok := d.lastStudy["@f"]; ok {
		t.Fatalf("a form that left the store keeps its old cursor %d: its return would start past its whole state", v)
	}
	if d.lastStudyLT["@f"] != 2 {
		t.Fatalf("a form that left the store starts its next window at LT %d, not where it left: the window would replay the rows before it", d.lastStudyLT["@f"])
	}
	d.Skip(arialog.Entry[message.Message]{LT: 3, StudyVersions: map[string]uint64{"@f": 3}})
	if d.lastStudy["@f"] != 3 {
		t.Fatalf("the returned form's cursor is %d, want 3", d.lastStudy["@f"])
	}
}

func TestAStudyThatEndsAtItsSourcesMoveIsForgottenSoItsReturnStartsWhole(t *testing.T) {
	d := NewDeriver(nil, nil)
	d.Skip(arialog.Entry[message.Message]{LT: 1, StudyVersions: map[string]uint64{"@f": 40}})
	told := arialog.Entry[message.Message]{LT: 2, StudyVersions: map[string]uint64{"@f": 41},
		Payload: message.Message{Role: message.RoleInput, Study: &message.StudyMark{FormID: "@f"}}}
	d.Commit(told, message.Message{Role: message.RoleInput, StudyPatches: map[string][]message.Patch{"@f": nil}})
	if v, ok := d.lastStudy["@f"]; ok {
		t.Fatalf("the cursor %d of the old home's death outlives the study: the destination's change numbered %d is skipped on return", v, v)
	}
	d.Skip(arialog.Entry[message.Message]{LT: 3, StudyVersions: map[string]uint64{"@f": 41}})
	if d.lastStudy["@f"] != 41 {
		t.Fatalf("the returned form's cursor is %d, want 41", d.lastStudy["@f"])
	}
}
