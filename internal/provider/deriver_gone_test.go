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
	if _, ok := d.lastStudyLT["@f"]; ok {
		t.Fatal("a form that left the store keeps its window start")
	}
	d.Skip(arialog.Entry[message.Message]{LT: 3, StudyVersions: map[string]uint64{"@f": 3}})
	if d.lastStudy["@f"] != 3 {
		t.Fatalf("the returned form's cursor is %d, want 3", d.lastStudy["@f"])
	}
}
