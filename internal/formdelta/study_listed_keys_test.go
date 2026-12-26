package formdelta

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

func TestAnOldRecordOfAListedStudyIsReadWithItsKeysAlone(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"goal": `"0"`, "status": `"0"`, "private": `"0"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	snap, err := be.FormState(aria)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]json.RawMessage{form.StudyKeysKey + "." + src: json.RawMessage(`["goal","status"]`)}
	if _, err := be.ApplyFormPrivileged(aria, form.Build(snap, listed, nil)); err != nil {
		t.Fatal(err)
	}
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log, message.RoleInput)
	if _, err := be.ApplyForm(src, patchOf(map[string]string{"goal": `"1"`, "status": `"1"`, "private": `"1"`})); err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log, message.RoleOutput)

	seen := map[string]bool{}
	for _, record := range PerRecord(be, aria, log.Read()) {
		for key := range record {
			if rest, ok := strings.CutPrefix(key, src+"."); ok {
				seen[rest] = true
			}
		}
	}
	if !seen["goal"] || !seen["status"] || seen["private"] {
		t.Fatalf("the record was read with %v, want goal and status", seen)
	}
}
