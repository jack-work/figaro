package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

// The door refuses twin keys, which hides the stages behind it. These tests
// call past the door so each stage still answers for itself.

func TestDressingALoneFoldedFormLeavesOneFormAndNoOutfits(t *testing.T) {
	q := newQuaTraceRig(t)
	raw := json.RawMessage(`{"figaro_id":"` + q.aria + `","text":"hi","fOrM":{"outfits":["mock"]}}`)
	out, err := q.r.hs.DressParamsForTest(asOwner(), rpc.MethodQua, q.aria, raw)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	forms := 0
	for k := range fields {
		if rpc.FoldName(k) == "FORM" {
			forms++
		}
	}
	if forms != 1 {
		t.Fatalf("dressed params carry %d form keys: %s", forms, out)
	}
	var req rpc.QuaRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	if req.Form == nil || len(req.Form.Outfits) != 0 {
		t.Fatalf("outfits survived the dress: %s", out)
	}
}

func TestBehindTheDoorAGuestsTraceparentCannotFlipTheForm(t *testing.T) {
	q := newQuaTraceRig(t)
	held := q.ttlNow()
	evil := setPatch(t, "system.ttl", `"999h"`)
	safe := setPatch(t, "system.ttl", held)
	raw := json.RawMessage(`{"figaro_id":"` + q.aria + `","text":"hi","traceparent":"00-` + guestsTrace + `-00f067aa0ba902b7-01","form":` + evil + `,"FORM":` + safe + `}`)
	if _, err := q.r.hs.BehindTheDoorForTest(rpc.MethodQua)(as("user", "guest"), raw); err == nil {
		q.turnTrace(t)
	}
	if got := q.ttlNow(); got != held {
		t.Fatalf("behind the door a guest moved the owner-held ttl to %s", got)
	}
}
