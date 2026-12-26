package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTheConversionWidensNoStudyHeldAsAList(t *testing.T) {
	got, want, _ := convertStudies(t, studiedSource{
		born:   map[string]json.RawMessage{"goal": text("a"), "status": text("a"), "private": text("a")},
		listed: []string{"goal", "status"},
		windows: []studiedChange{
			{set: map[string]json.RawMessage{"goal": text("b"), "private": text("b")}},
			{set: map[string]json.RawMessage{"status": text("c"), "private": text("c")}},
			{set: map[string]json.RawMessage{"private": text("d")}},
		},
	})
	for i, row := range got {
		if strings.Contains(row, "private") {
			t.Errorf("row %d holds a key that was never shown: %s", i, row)
		}
	}
	for i, key := range map[int]string{1: ".goal", 2: ".status"} {
		if !strings.Contains(got[i], key) {
			t.Errorf("row %d lost %s: %s", i, key, got[i])
		}
	}
	requireRows(t, got, want)
}
