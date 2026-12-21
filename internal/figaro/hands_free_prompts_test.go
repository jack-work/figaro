package figaro

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type handsFreeSend struct {
	Text      string `json:"text"`
	HandsFree bool   `json:"hands_free"`
	Sender    string `json:"sender"`
	Principal string `json:"principal"`
}

type handsFreeBlock struct {
	Text      string `json:"text"`
	HandsFree bool   `json:"hands_free"`
}

type handsFreePromptRow struct {
	Name    string           `json:"name"`
	Sends   []handsFreeSend  `json:"sends"`
	Respool bool             `json:"respool"`
	Blocks  []handsFreeBlock `json:"blocks"`
	Spoken  bool             `json:"spoken"`
}

// Defends A1-A5, A12 and A18: a spoken segment keeps its own block through
// a merge and a respool, and a drained item reports spoken only when all of it was.
func TestHandsFreePromptRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "hands_free_prompts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []handsFreePromptRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			var events []event
			for _, s := range row.Sends {
				events = append(events, event{typ: eventUserPrompt, text: s.Text, segments: []promptSegment{{sender: s.Sender, principal: s.Principal, text: s.Text, handsFree: s.HandsFree}}})
			}
			merged, ok := mergePromptEvents(events)
			if !ok {
				t.Fatal("nothing merged")
			}
			if row.Respool {
				data, err := json.Marshal(spooled(merged))
				if err != nil {
					t.Fatal(err)
				}
				var back spooledPrompt
				if err := json.Unmarshal(data, &back); err != nil {
					t.Fatal(err)
				}
				merged = back.event()
			}
			blocks := senderRuns(merged.segments)
			if len(blocks) != len(row.Blocks) {
				t.Fatalf("got %d blocks, want %d: %+v", len(blocks), len(row.Blocks), blocks)
			}
			for i, want := range row.Blocks {
				if blocks[i].Text != want.Text || blocks[i].HandsFree != want.HandsFree {
					t.Errorf("block %d = %q hands_free=%v, want %q hands_free=%v", i, blocks[i].Text, blocks[i].HandsFree, want.Text, want.HandsFree)
				}
			}
			if got := spoken(merged); got != row.Spoken {
				t.Errorf("drained hands_free = %v, want %v", got, row.Spoken)
			}
		})
	}
}
