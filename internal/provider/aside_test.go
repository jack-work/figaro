package provider

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

// A row with a reminder in it depends on wording and on form history, and both
// change: it may come out the same today and not on the day it is needed.
func TestARowWithAReminderIsNotMadeOfItsRecordAlone(t *testing.T) {
	log := arialog.NewMemLog[message.Message]()
	stamp(t, log, "the form moved", 2)
	stamp(t, log, "nothing moved", 2)
	stamp(t, log, "it moved again", 4)
	on := NewOnAppend("fake",
		func(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
			raw, err := json.Marshal(fmt.Sprintf("%s, %d patches", m.Content[0].Text, len(m.Patches)))
			return []json.RawMessage{raw}, err
		},
		func() string { return "fp/v1" },
		func(string) Form { return newFakeBoundForm(2, 3, 4) },
		func(string) map[string]Form { return nil },
		nil)
	var alone []bool
	remake := on.Rebuild("aria", log, nil)
	for _, e := range log.Read() {
		row, owed, recordAlone, err := remake(e)
		if err != nil || !owed {
			t.Fatalf("%s: owed %v: %v", row, owed, err)
		}
		alone = append(alone, recordAlone)
	}
	if want := []bool{false, true, false}; !slices.Equal(alone, want) {
		t.Fatalf("made of the record alone %v, want %v", alone, want)
	}
}
