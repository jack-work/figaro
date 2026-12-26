package provider

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

func TestAnOldRecordOfAListedStudyIsRenderedAsItWasBefore(t *testing.T) {
	bound := form.Snapshot{}.SetPath(form.StudyKeysKey+".@f1", json.RawMessage(`["goal","status"]`))
	msg := message.Message{
		Role: message.RoleInput,
		StudyPatches: map[string][]message.Patch{"@f1": {form.Build(form.Snapshot{}, map[string]json.RawMessage{
			"goal": mustJSON("1"), "status": mustJSON("2"), "private": mustJSON("3"),
		}, nil)}},
		StudyAt: map[string]uint64{"@f1": 7},
	}
	want := []string{Reminder("study:@f1", `{"changes":1,"set":{"goal":"1","status":"2"},"version":7}`)}
	if got := StudyReminderTexts(msg, bound); !slices.Equal(got, want) {
		t.Fatalf("rendered %q, want %q", got, want)
	}
}
