package rpc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type handsFreeWireRow struct {
	Name      string          `json:"name"`
	Wire      json.RawMessage `json:"wire"`
	HandsFree bool            `json:"hands_free"`
	Encodes   string          `json:"encodes"`
}

type quaRequestBeforeHandsFree struct {
	Text        string     `json:"text"`
	Form        *FormInput `json:"form,omitempty"`
	Images      []QuaImage `json:"images,omitempty"`
	TraceParent string     `json:"traceparent,omitempty"`
	Exact       bool       `json:"exact,omitempty"`
}

func TestHandsFreeQuaWireRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "hands_free_wire.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []handsFreeWireRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			var req QuaRequest
			if err := json.Unmarshal(row.Wire, &req); err != nil {
				t.Fatal(err)
			}
			if req.HandsFree != row.HandsFree {
				t.Fatalf("hands_free = %v, want %v", req.HandsFree, row.HandsFree)
			}
			out, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != row.Encodes {
				t.Fatalf("encodes %s, want %s", out, row.Encodes)
			}
			var old quaRequestBeforeHandsFree
			if err := json.Unmarshal(row.Wire, &old); err != nil {
				t.Fatalf("a daemon without the field refused the qua: %v", err)
			}
			if old.Text != req.Text {
				t.Fatalf("a daemon without the field read text %q, want %q", old.Text, req.Text)
			}
		})
	}
}

func TestDrainedQueuedPromptKeepsHandsFree(t *testing.T) {
	raw, _ := json.Marshal(QueuedPrompt{ID: 3, Text: "spoken", HandsFree: true})
	var back QueuedPrompt
	if err := json.Unmarshal(raw, &back); err != nil || !back.HandsFree {
		t.Fatalf("drained payload lost hands_free: %s -> %+v, %v", raw, back, err)
	}
	typed, _ := json.Marshal(QueuedPrompt{ID: 4, Text: "typed"})
	if string(typed) != `{"id":4,"text":"typed"}` {
		t.Fatalf("a typed item must encode as before, got %s", typed)
	}
}
