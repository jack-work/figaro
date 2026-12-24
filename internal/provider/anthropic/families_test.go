package anthropic

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
)

// One row is one model family on the messages format: the shape of thinking it
// takes ("any" is either), the refusal it gives to the other and to unsigned
// thinking that comes back, the shape of each request figaro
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
	RefusalBack    string          `json:"refusal_back"`
	Code           string          `json:"code"`
	Status         int             `json:"status"`
	RefusalBody    json.RawMessage `json:"refusal_body"`
	Pinned         bool            `json:"pinned"`
	Unsigned       bool            `json:"unsigned"`
	Redacted       bool            `json:"redacted"`
	Turns          []familyTurn    `json:"turns"`
	Thinking       json.RawMessage `json:"thinking"`
	OutputConfig   json.RawMessage `json:"output_config"`
}

// Back is the thinking the last request of the turn carries. Model, when set,
// is the model the figaro is moved to before the turn.
type familyTurn struct {
	Model  string   `json:"model"`
	Back   []string `json:"back"`
	Answer string   `json:"answer"`
	Sent   []string `json:"sent"`
	Fails  string   `json:"fails"`
}

type familyRequest struct {
	Thinking     json.RawMessage `json:"thinking"`
	OutputConfig json.RawMessage `json:"output_config"`
	Messages     []nativeMessage `json:"messages"`
}

func (r familyRequest) thinkingBack() []string {
	var back []string
	for _, m := range r.Messages {
		for _, b := range m.Content {
			if b.Type == "redacted_thinking" {
				back = append(back, b.Data)
			}
			if b.Type != "thinking" {
				continue
			}
			said := b.Thinking
			if b.Signature != "" {
				said += ", " + b.Signature
			}
			back = append(back, said)
		}
	}
	return back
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
		shape, said := req.shape(), row.Refusal
		refusesBack := row.RefusalBack != "" && len(req.thinkingBack()) > 0
		if refusesBack {
			said = row.RefusalBack
		}
		if refusesBack || shape != row.Takes && row.Takes != "any" {
			if shape == thinkingBudgeted && row.RefusalEnabled != "" {
				said = row.RefusalEnabled
			}
			body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "code": row.Code, "message": said}})
			if row.RefusalBody != nil {
				body = row.RefusalBody
			}
			return cmp.Or(row.Status, http.StatusBadRequest), string(body)
		}
		*answers++
		blocks := []nativeBlock{{Type: "thinking", Thinking: fmt.Sprintf("thought %d", *answers), Signature: fmt.Sprintf("signature %d", *answers)}}
		if row.Unsigned {
			blocks[0].Signature = ""
		}
		if turn.Answer == "tool" {
			blocks = append(blocks, nativeBlock{Type: "tool_use", ID: fmt.Sprintf("toolu_%d", *answers), Name: "bash"})
			if row.Redacted {
				blocks = append(blocks, nativeBlock{Type: "redacted_thinking", Data: fmt.Sprintf("redacted %d", *answers)})
			}
			return http.StatusOK, streamed(blocks, "tool_use")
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
		if turn.Model != "" {
			moved, _ := json.Marshal(turn.Model)
			r.set(f, map[string]json.RawMessage{"system.model": moved})
		}
		before := len(r.vendor.sent)
		err := r.send(f)
		var shapes, back []string
		for _, raw := range r.vendor.sent[before:] {
			var req familyRequest
			require.NoError(t, json.Unmarshal(raw, &req))
			shapes, back = append(shapes, req.shape()), req.thinkingBack()
		}
		require.Equal(t, turn.Sent, shapes, "turn %d", n+1)
		require.Equal(t, turn.Back, back, "turn %d: the thinking that goes back", n+1)
		if turn.Fails != "" {
			require.ErrorContains(t, err, turn.Fails, "turn %d", n+1)
			continue
		}
		require.NoError(t, err, "turn %d", n+1)
		entries := r.log(f).Read()
		shown := entries[len(entries)-1].Payload.Content
		require.Equal(t, message.ContentThinking, shown[0].Type)
		require.Equal(t, fmt.Sprintf("thought %d", answers), shown[0].Text)
		if turn.Answer == "tool" {
			r.closeCalls(f, prefixStep{}, false)
		} else {
			r.prompt(f, prefixStep{Prompt: &message.Content{Text: "and tomorrow"}})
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

// A vendor may quote in its refusal the message it refused, so the line about
// the healing says what was done and never what the vendor said.
func TestTheHealingIsLoggedWithoutTheVendorsWords(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)

	asked := 0
	err := (&Anthropic{}).sendInTheShapeTheModelTakes(context.Background(), func() error {
		if asked++; asked == 1 {
			return &thinkingShapeRefused{err: errors.New("quoted: my private message"), status: 422, model: "some-model", takes: thinkingAsBefore}
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, asked)
	require.Contains(t, log.String(), "model=some-model status=422 why=\"it names no cause\"")
	require.NotContains(t, log.String(), "private message")
}
