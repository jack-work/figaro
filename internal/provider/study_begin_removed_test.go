package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// A study's first block is the form as it is. A key the window removed is
// not part of that state, and naming it only tells the model about a value it
// never saw.
func TestAStudysFirstBlockNamesNoRemovedKey(t *testing.T) {
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": json.RawMessage(`"b"`)}, []string{"gonekey"})
	msg := message.Message{
		Study:        &message.StudyMark{FormID: "@f", Began: true},
		StudyPatches: map[string][]message.Patch{"@f": {patch}},
		StudyAt:      map[string]uint64{"@f": 3},
	}
	texts := strings.Join(StudyReminderTexts(msg, form.Snapshot{}), "\n")
	if !strings.Contains(texts, `"brief"`) {
		t.Fatalf("the first block lost the state: %s", texts)
	}
	if strings.Contains(texts, "gonekey") {
		t.Fatalf("the first block names a removed key: %s", texts)
	}
}
