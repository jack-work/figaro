package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// boundWith is a bound form carrying exactly the given keys.
func boundWith(set map[string]json.RawMessage) form.Snapshot {
	return form.Snapshot{}.Apply(form.Build(form.Snapshot{}, set, nil))
}

func limitKeys(keyBytes, total int) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		form.DeltaKeyBytesKey: json.RawMessage(itoa(keyBytes)),
		form.DeltaBytesKey:    json.RawMessage(itoa(total)),
	}
}

func withIncantation(set map[string]json.RawMessage, inc map[string]string) map[string]json.RawMessage {
	raw, _ := json.Marshal(inc)
	set[form.StudyIncantationKey] = raw
	return set
}

func deltaOf(fid string, set map[string]json.RawMessage, removed []string) message.Message {
	return message.Message{
		Role:         message.RoleInput,
		StudyPatches: map[string][]message.Patch{fid: {form.Build(form.Snapshot{}, set, removed)}},
		StudyAt:      map[string]uint64{fid: 9},
	}
}

func manyKeys(n int, name string, value string) map[string]json.RawMessage {
	set := map[string]json.RawMessage{}
	for i := 0; i < n; i++ {
		set[fmt.Sprintf(name, i)] = mustJSON(value)
	}
	return set
}

// C: on a cut block, ontruncate is the say and the elision count stays; the
// fixed "fig form ... show" note is gone.
func TestStudyCut_OnTruncateReplacesTheElisionNote(t *testing.T) {
	bound := boundWith(withIncantation(limitKeys(1024, 2048), map[string]string{"onupdate": "heed it", "ontruncate": "page it by key"}))
	body := blockJSON(t, StudyReminderTexts(deltaOf("@f1", manyKeys(200, "issue.%03d", strings.Repeat("v", 40)), nil), bound)[0])
	if body["say"] != "page it by key" {
		t.Fatalf("a cut block must say ontruncate, got %v", body["say"])
	}
	n, isNum := body["elided"].(float64)
	if !isNum || n <= 0 {
		t.Fatalf("the elision count must stay as a number: %v", body["elided"])
	}
	small := blockJSON(t, StudyReminderTexts(deltaOf("@f1", map[string]json.RawMessage{"a": mustJSON("1")}, nil), bound)[0])
	if small["say"] != "heed it" {
		t.Fatalf("an uncut block keeps onupdate, got %v", small["say"])
	}
	if _, ok := small["elided"]; ok {
		t.Fatal("an uncut block has no elided field")
	}
}

// C: a cut VALUE (delta_key_bytes) is a cut block too.
func TestStudyCut_ValueCutSaysOnTruncate(t *testing.T) {
	bound := boundWith(withIncantation(limitKeys(64, 2048), map[string]string{"ontruncate": "page it by key"}))
	body := blockJSON(t, StudyReminderTexts(deltaOf("@f1", map[string]json.RawMessage{"blob": mustJSON(strings.Repeat("x", 500))}, nil), bound)[0])
	if body["say"] != "page it by key" {
		t.Fatalf("a block with a cut value must say ontruncate, got %v", body["say"])
	}
}

// C: unset, the old note renders byte for byte (history keeps its bytes).
func TestStudyCut_NoOnTruncateKeepsTheNote(t *testing.T) {
	bound := boundWith(limitKeys(1024, 2048))
	body := blockJSON(t, StudyReminderTexts(deltaOf("@f1", manyKeys(200, "issue.%03d", strings.Repeat("v", 40)), nil), bound)[0])
	note, _ := body["elided"].(string)
	if !strings.Contains(note, "fig form @f1 show") {
		t.Fatalf("without ontruncate the elision note stays: %v", body["elided"])
	}
}

// D: with system.delta_bytes set, key names count (the wire idx-1585 shape:
// 354 keys whose values fit 8 KiB but whose names push the block ~2x over).
func TestStudyCut_DeltaBytesCountsKeyNames(t *testing.T) {
	set := manyKeys(354, "decision.pivot.option_%03d.rationale", strings.Repeat("r", 21))
	values := 0
	for _, v := range set {
		values += len(v)
	}
	if values > 8192 {
		t.Fatalf("fixture: values alone (%d) must fit 8192", values)
	}
	explicit := blockJSON(t, StudyReminderTexts(deltaOf("@f1", set, nil), boundWith(limitKeys(2048, 8192)))[0])
	if _, ok := explicit["elided"]; !ok {
		t.Fatal("delta_bytes set on the bound form must count key names: this block is ~2x the cap")
	}
	inner := blockJSON(t, StudyReminderTexts(deltaOf("@f1", set, nil), boundWith(limitKeys(2048, 8192)))[0])
	shown, _ := inner["set"].(map[string]any)
	b, _ := json.Marshal(shown)
	if len(b) > 8192+512 {
		t.Fatalf("the shown set is %d bytes, well over delta_bytes 8192", len(b))
	}
}

// D: an UNSET delta_bytes keeps value-only counting, so a stamp rendered
// before the key was set re-renders byte-identical.
func TestStudyCut_UnsetDeltaBytesKeepsOldCounting(t *testing.T) {
	set := manyKeys(354, "decision.pivot.option_%03d.rationale", strings.Repeat("r", 21))
	body := blockJSON(t, StudyReminderTexts(deltaOf("@f1", set, nil), form.Snapshot{})[0])
	if _, ok := body["elided"]; ok {
		t.Fatal("unset delta_bytes must keep the old value-only count (8,142 value bytes < 8192: nothing elided)")
	}
}

// D: the removed list counts against delta_bytes too.
func TestStudyCut_RemovedListCounts(t *testing.T) {
	var gone []string
	for i := 0; i < 100; i++ {
		gone = append(gone, fmt.Sprintf("stale.entry_number_%03d", i))
	}
	set := manyKeys(10, "fresh.%02d", strings.Repeat("f", 100))
	body := blockJSON(t, StudyReminderTexts(deltaOf("@f1", set, gone), boundWith(limitKeys(2048, 2048)))[0])
	shown, _ := body["set"].(map[string]any)
	if len(shown) >= 10 {
		t.Fatalf("2.8 KB of removed names must spend the 2048 budget before values: %d of 10 values shown", len(shown))
	}
}

// C on the snapshot a study begins with: a cut snapshot says ontruncate with
// its elision count.
func TestStudyCut_BeganSnapshotSaysOnTruncate(t *testing.T) {
	msg := message.Message{
		Role:         message.RoleInput,
		Study:        &message.StudyMark{FormID: "@f2", Began: true},
		StudyPatches: map[string][]message.Patch{"@f2": {form.Build(form.Snapshot{}, manyKeys(200, "prs_slim.%03d", strings.Repeat("p", 40)), nil)}},
		StudyAt:      map[string]uint64{"@f2": 4},
	}
	bound := boundWith(withIncantation(limitKeys(1024, 2048), map[string]string{"onstudy": "watch it", "ontruncate": "page it by key"}))
	body := blockJSON(t, StudyReminderTexts(msg, bound)[0])
	if body["say"] != "page it by key" {
		t.Fatalf("a cut began snapshot must say ontruncate, got %v", body["say"])
	}
	if n, ok := body["elided"].(float64); !ok || n <= 0 {
		t.Fatalf("a cut began snapshot must carry its elision count: %v", body["elided"])
	}
}

// A small delta under 2048/1024 renders exactly as before.
func TestStudyCut_SmallDeltaUnchanged(t *testing.T) {
	msg := deltaOf("@f1", map[string]json.RawMessage{"a": mustJSON("1"), "b": mustJSON("2"), "c": mustJSON("3")}, nil)
	got := StudyReminderTexts(msg, boundWith(limitKeys(1024, 2048)))
	want := StudyReminderTexts(msg, form.Snapshot{})
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("a small delta must render unchanged:\n got %q\nwant %q", got, want)
	}
}
