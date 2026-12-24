package rpc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type handsFreeWireRow struct {
	Type      string          `json:"type"`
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
			var (
				hands bool
				out   []byte
				err   error
			)
			switch row.Type {
			case "QuaRequest":
				var req QuaRequest
				if err := json.Unmarshal(row.Wire, &req); err != nil {
					t.Fatal(err)
				}
				hands = req.HandsFree
				out, err = json.Marshal(req)
				var old quaRequestBeforeHandsFree
				if err := json.Unmarshal(row.Wire, &old); err != nil {
					t.Fatalf("a daemon without the field refused the qua: %v", err)
				}
				if old.Text != req.Text {
					t.Fatalf("a daemon without the field read text %q, want %q", old.Text, req.Text)
				}
			case "QueuedPrompt":
				var q QueuedPrompt
				if err := json.Unmarshal(row.Wire, &q); err != nil {
					t.Fatal(err)
				}
				hands = q.HandsFree
				out, err = json.Marshal(q)
			default:
				t.Fatalf("unknown type %q", row.Type)
			}
			if err != nil {
				t.Fatal(err)
			}
			if hands != row.HandsFree {
				t.Fatalf("hands_free = %v, want %v", hands, row.HandsFree)
			}
			if string(out) != row.Encodes {
				t.Fatalf("encodes %s, want %s", out, row.Encodes)
			}
		})
	}
}
