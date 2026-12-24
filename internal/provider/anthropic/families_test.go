package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
)

// One row is one model family on the messages format: the shape of thinking it
// takes, the refusal it gives to the other, the shape of each request figaro
// sends turn by turn, and the thinking keys of the last request. A new family
// is a new row.
type familyRow struct {
	Name           string          `json:"name"`
	Model          string          `json:"model"`
	Effort         string          `json:"effort"`
	Budget         int             `json:"budget"`
	Takes          string          `json:"takes"`
	Refusal        string          `json:"refusal"`
	RefusalEnabled string          `json:"refusal_enabled"`
	Pinned         bool            `json:"pinned"`
	Turns          []familyTurn    `json:"turns"`
	Thinking       json.RawMessage `json:"thinking"`
	OutputConfig   json.RawMessage `json:"output_config"`
}

type familyTurn struct {
	Answer string   `json:"answer"`
	Sent   []string `json:"sent"`
	Fails  string   `json:"fails"`
}

type familyRequest struct {
	Thinking     json.RawMessage `json:"thinking"`
	OutputConfig json.RawMessage `json:"output_config"`
}

func (r familyRequest) shape() string {
	var thinking struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(r.Thinking, &thinking)
	return thinking.Type
}

func (row familyRow) replies(turn *familyTurn, answers *int) func([]byte) (int, string) {
	return func(raw []byte) (int, string) {
		var req familyRequest
		_ = json.Unmarshal(raw, &req)
		if shape := req.shape(); shape != row.Takes {
			said := row.Refusal
			if shape == thinkingBudgeted && row.RefusalEnabled != "" {
				said = row.RefusalEnabled
			}
			body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": said}})
			return http.StatusBadRequest, string(body)
		}
		*answers++
		blocks := []nativeBlock{{Type: "thinking", Thinking: fmt.Sprintf("thought %d", *answers), Signature: fmt.Sprintf("signature %d", *answers)}}
		if turn.Answer == "tool" {
			return http.StatusOK, streamed(append(blocks, nativeBlock{Type: "tool_use", ID: fmt.Sprintf("toolu_%d", *answers), Name: "bash"}), "tool_use")
		}
		return http.StatusOK, streamed(append(blocks, nativeBlock{Type: "text", Text: "done"}), "end_turn")
	}
}

func (row familyRow) run(t *testing.T, routed bool) {
	r := newPrefixRig(t, prefixAct{Pinned: row.Pinned}, routed)
	f := r.figaros["one"]
	keys := map[string]any{"system.model": row.Model, "system.thinking_effort": row.Effort}
	if row.Budget > 0 {
		keys["system.thinking_budget"] = row.Budget
	}
	set := map[string]json.RawMessage{}
	for k, v := range keys {
		set[k], _ = json.Marshal(v)
	}
	r.set(f, set)
	r.prompt(f, prefixStep{Prompt: &message.Content{Text: "what day is it"}})

	var turn familyTurn
	answers := 0
	r.vendor.reply = row.replies(&turn, &answers)
	for n, next := range row.Turns {
		turn = next
		before := len(r.vendor.sent)
		err := r.send(f)
		var shapes []string
		for _, raw := range r.vendor.sent[before:] {
			var req familyRequest
			require.NoError(t, json.Unmarshal(raw, &req))
			shapes = append(shapes, req.shape())
		}
		require.Equal(t, turn.Sent, shapes, "turn %d", n+1)
		if turn.Fails != "" {
			require.ErrorContains(t, err, turn.Fails, "turn %d", n+1)
			continue
		}
		require.NoError(t, err, "turn %d", n+1)
		entries := r.log(f).Read()
		shown := entries[len(entries)-1].Payload.Content
		require.Equal(t, message.ContentThinking, shown[0].Type)
		require.Equal(t, fmt.Sprintf("thought %d", answers), shown[0].Text)
		if answers > 1 {
			last := string(r.vendor.sent[len(r.vendor.sent)-1])
			require.Contains(t, last, fmt.Sprintf(`"signature":"signature %d"`, answers-1), "the thinking before a tool call goes back with its result")
		}
		if turn.Answer == "tool" {
			r.closeCalls(f, prefixStep{}, false)
		}
	}
	var last familyRequest
	require.NoError(t, json.Unmarshal(r.vendor.sent[len(r.vendor.sent)-1], &last))
	require.JSONEq(t, string(row.Thinking), string(last.Thinking))
	require.Equal(t, len(row.OutputConfig) > 0, len(last.OutputConfig) > 0, "output_config: %s", last.OutputConfig)
	if len(row.OutputConfig) > 0 {
		require.JSONEq(t, string(row.OutputConfig), string(last.OutputConfig))
	}
}

func TestEachModelFamilyOnTheMessagesFormat(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "families.json"))
	require.NoError(t, err)
	var rows []familyRow
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&rows))
	for _, row := range rows {
		for _, route := range []string{"direct", "routed"} {
			t.Run(row.Name+"/"+route, func(t *testing.T) { row.run(t, route == "routed") })
		}
	}
}
