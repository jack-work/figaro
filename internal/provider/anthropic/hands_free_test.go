package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

func handsFreeRequest(t *testing.T, log []message.Message) []json.RawMessage {
	t.Helper()
	be, aria := store.NewTestAria(t, "d", message.Patch{})
	figLog, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range log {
		if _, err := figLog.Append(arialog.Entry[message.Message]{Payload: m}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := be.OpenTranslator(aria, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(provider.Knobs{Model: "claude-test", MaxTokens: 64}, nilResolver{},
		func(string) (arialog.Log[[]json.RawMessage], error) { return rows, nil })
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Messages []json.RawMessage `json:"messages"`
	}
	_ = a.SendWithTransport(context.Background(), provider.SendInput{AriaID: aria, FigLog: figLog, MaxTokens: 64}, &recordingBus{}, false,
		func(_ context.Context, body *provider.RequestBody, _ http.Header) (*http.Response, error) {
			req, _ := http.NewRequest("POST", "http://x", nil)
			body.Attach(req)
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &sent); err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(sseBody(evStart, evText, evDelta("end_turn"), evStop)))}, nil
		})
	if len(sent.Messages) == 0 {
		t.Fatal("no request was sent")
	}
	return sent.Messages
}

func spokenToolTurn(calls, resultBytes int) []message.Message {
	log := []message.Message{{Role: message.RoleInput, Content: []message.Content{{Type: message.ContentProse, Text: "list every file", HandsFree: true}}}}
	for i := 1; i <= calls; i++ {
		id := fmt.Sprintf("call_%d", i)
		log = append(log,
			message.Message{Role: message.RoleOutput, Content: []message.Content{{Type: message.ContentToolInvoke, ToolCallID: id, ToolName: "bash", Arguments: map[string]any{"command": "ls"}}}},
			message.Message{Role: message.RoleInput, Content: []message.Content{message.ToolResultContent(id, "bash", strings.Repeat("f", resultBytes), false)}},
		)
	}
	return log
}

// A16, A20 and A21: across a spoken ten-tool turn and the typed turn after
// it, only the guided tail stops being a shared prefix; the tail cache
// marker never sits on the block that carries the guidance; the spoken
// block's bytes never change.
func TestHandsFreeGuidanceCostsOneMessageOfCache(t *testing.T) {
	turnN := spokenToolTurn(10, 8<<10)
	reqN := handsFreeRequest(t, turnN)
	turnN1 := append(append([]message.Message(nil), turnN...),
		message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent(strings.Repeat("a", 2<<10))}},
		message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("thanks, now the tests")}},
	)
	reqN1 := handsFreeRequest(t, turnN1)

	if !bytes.Equal(reqN[0], reqN1[0]) {
		t.Errorf("the spoken block changed between turns:\n%s\n%s", reqN[0], reqN1[0])
	}
	if strings.Contains(string(joinHandsFreeRows(reqN1)), "hands-free-reply") {
		t.Error("the typed turn still carries the guidance")
	}

	n, n1 := unmarked(joinHandsFreeRows(reqN)), unmarked(joinHandsFreeRows(reqN1))
	shared := 0
	for shared < len(n) && shared < len(n1) && n[shared] == n1[shared] {
		shared++
	}
	miss := len(n) - shared
	last := reqN[len(reqN)-1]
	if miss >= len(unmarked(last)) || miss*20 >= len(n) {
		t.Errorf("%d of %d bytes stop being a shared prefix; the guided tail is %d", miss, len(n), len(last))
	}

	var tail nativeMessage
	if err := json.Unmarshal(last, &tail); err != nil {
		t.Fatal(err)
	}
	for _, b := range tail.Content {
		if b.Type == "text" {
			t.Errorf("a top-level text block in a results-only message: %q", b.Text)
		}
	}
	marked := 0
	for _, raw := range reqN {
		var m nativeMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		for _, b := range m.Content {
			if b.CacheControl == nil {
				continue
			}
			marked++
			inner, _ := json.Marshal(b)
			if strings.Contains(string(inner), "hands-free-reply") {
				t.Errorf("the cache marker sits on the guided block: %s", inner)
			}
		}
	}
	if marked == 0 {
		t.Error("the tail cache marker was lost")
	}
	if !strings.Contains(string(last), strings.Repeat("f", 8<<10)) {
		t.Error("the guided tool result lost its text")
	}
	if !strings.Contains(string(last), "hands-free-reply") {
		t.Error("the guidance is not on the newest input")
	}
}

func joinHandsFreeRows(rows []json.RawMessage) []byte {
	out := make([][]byte, len(rows))
	for i, r := range rows {
		out[i] = r
	}
	return bytes.Join(out, []byte(","))
}
