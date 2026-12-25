package routed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/upstream"
)

// One row is one model family on the chat format: its catalog row, the effort
// the figaro has set, and turn by turn the vendor's stream, the effort of each
// request figaro sends, what is shown, and the assistant messages that go back
// in the last request. A new family is a new row.
type chatFamilyRow struct {
	Name    string           `json:"name"`
	Source  string           `json:"source"`
	Model   string           `json:"model"`
	Catalog map[string]any   `json:"catalog"`
	Effort  string           `json:"effort"`
	Earlier string           `json:"earlier"`
	Pinned  bool             `json:"pinned"`
	Turns   []chatFamilyTurn `json:"turns"`
}

// Refusals are the bodies answered before the stream, with 400 or with the
// status at the same place in Statuses. They come from the vendor, not from a
// gateway that is down, which the transport would ask again by itself. Shown is
// one "type: text" for each block of the message that lands. Raw, when set, is
// the whole stream, in place of Deltas and Finish.
// Fails is what the error of the turn says, Resumed that the agent asks again. A pinned row may ask once a turn.
type chatFamilyTurn struct {
	Refusals []string          `json:"refusals"`
	Statuses []int             `json:"statuses"`
	Deltas   []json.RawMessage `json:"deltas"`
	Finish   string            `json:"finish"`
	Raw      string            `json:"raw"`
	Efforts  []string          `json:"efforts"`
	Shown    []string          `json:"shown"`
	Fails    string            `json:"fails"`
	Resumed  bool              `json:"resumed"`
	Back     json.RawMessage   `json:"back"`
}

type chatFamilyRequest struct {
	Effort   *string          `json:"reasoning_effort"`
	Messages []map[string]any `json:"messages"`
}

type familyBus struct {
	nullBus
	streamed []string
	land     func(message.Message, provider.AssistantCache)
}

func (b *familyBus) PushDelta(c message.Content) {
	if n := len(b.streamed); n > 0 && strings.HasPrefix(b.streamed[n-1], string(c.Type)+": ") {
		b.streamed[n-1] += c.Text
		return
	}
	b.streamed = append(b.streamed, shownBlock(c))
}

func (b *familyBus) PushFigaro(m message.Message, cache ...provider.AssistantCache) {
	b.land(m, cache[0])
}

func shownBlock(c message.Content) string {
	return string(c.Type) + ": " + c.Text + c.ToolName
}

// A closing connection logs from a goroutine of its own, also after the test
// that opened it, so a log that is read while the process runs needs a lock.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A refusal may quote what it refused. This stands for a user's words in it.
const quotedInput = "QUOTED-INPUT"

func (row chatFamilyRow) run(t *testing.T) {
	var logged lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer func() {
		slog.SetDefault(before)
		require.NotContains(t, logged.String(), quotedInput, "the log carries what the refusal quoted")
	}()
	var turn chatFamilyTurn
	var sent []chatFamilyRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			entry := map[string]any{"id": row.Model, "supported_endpoints": []string{"/chat/completions"}}
			for k, v := range row.Catalog {
				entry[k] = v
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{entry}})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req chatFamilyRequest
		_ = json.Unmarshal(raw, &req)
		sent = append(sent, req)
		if len(turn.Refusals) > 0 {
			body := turn.Refusals[0]
			turn.Refusals = turn.Refusals[1:]
			status := http.StatusBadRequest
			if len(turn.Statuses) > 0 {
				status, turn.Statuses = turn.Statuses[0], turn.Statuses[1:]
			}
			w.Header().Set(upstream.ServedHeader, "vendor")
			http.Error(w, body, status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if turn.Raw != "" {
			_, _ = io.WriteString(w, turn.Raw)
			return
		}
		for _, delta := range turn.Deltas {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", delta)
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":9}}\n\ndata: [DONE]\n\n", turn.Finish)
	}))
	defer srv.Close()

	be, aria := store.NewTestAria(t, "d", message.Patch{})
	figLog, err := be.OpenFigIR(aria)
	require.NoError(t, err)
	say := func(role message.Role, blocks ...message.Content) uint64 {
		e, err := figLog.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: role, Content: blocks}})
		require.NoError(t, err)
		return e.LT
	}
	say(message.RoleInput, message.TextContent("what day is it"))
	if row.Earlier != "" {
		say(message.RoleOutput, message.Content{Type: message.ContentThinking, Text: "another model's thought"}, message.TextContent(row.Earlier))
		say(message.RoleInput, message.TextContent("look again"))
	}

	p := gatewayAt(t, "families"+strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return -1
	}, row.Name), "preset = \"gateway\"\nbase_url = \""+srv.URL+"/v1\"\n")
	p.translators = func(aria, ns string) (arialog.Log[[]json.RawMessage], error) { return be.OpenTranslator(aria, ns) }
	p.SetModel(row.Model)
	set := map[string]json.RawMessage{}
	if row.Effort != "" {
		set[provider.ThinkingEffortKey], _ = json.Marshal(row.Effort)
	}

	ctx := context.Background()
	if row.Pinned {
		ctx = provider.WithSingleAttempt(ctx)
	}
	for n, next := range row.Turns {
		turn = next
		sent = nil
		var landed []string
		var calls []message.Content
		bus := &familyBus{land: func(m message.Message, cache provider.AssistantCache) {
			lt := say(message.RoleOutput, m.Content...)
			for _, c := range m.Content {
				landed = append(landed, shownBlock(c))
				if c.Type == message.ContentToolInvoke {
					calls = append(calls, message.Content{Type: message.ContentToolResult, ToolCallID: c.ToolCallID, Text: "Thursday"})
				}
			}
			native, err := be.OpenTranslator(aria, cache.Namespace)
			require.NoError(t, err)
			_, err = native.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: lt, Payload: cache.Payload, Fingerprint: cache.Fingerprint})
			require.NoError(t, err)
		}}
		err := p.Send(ctx, provider.SendInput{
			AriaID: aria, FigLog: figLog, MaxTokens: 64, Snapshot: form.FromMap(set),
		}, bus)
		if next.Fails == "" {
			require.NoError(t, err, "turn %d", n+1)
		} else {
			require.ErrorContains(t, err, next.Fails, "turn %d", n+1)
			cut, resumed := provider.AsStreamCut(err)
			require.Equal(t, next.Resumed, resumed, "turn %d: the agent resumes a cut stream", n+1)
			if resumed {
				require.Equal(t, p.Name(), cut.Provider)
			}
		}

		var efforts []string
		for _, req := range sent {
			if req.Effort == nil {
				efforts = append(efforts, "")
				continue
			}
			efforts = append(efforts, *req.Effort)
		}
		require.Equal(t, next.Efforts, efforts, "turn %d: the effort of each request", n+1)
		require.Equal(t, next.Shown, landed, "turn %d: what is kept", n+1)
		for i, block := range bus.streamed {
			if len(landed) > 0 {
				require.Equal(t, landed[i], block, "turn %d: what is streamed", n+1)
			}
		}
		back := []map[string]any{}
		for _, m := range sent[len(sent)-1].Messages {
			if m["role"] == "assistant" {
				delete(m, "role")
				back = append(back, m)
			}
		}
		if len(next.Back) == 0 {
			next.Back = json.RawMessage(`[]`)
		}
		got, _ := json.Marshal(back)
		require.JSONEq(t, string(next.Back), string(got), "turn %d: what goes back", n+1)
		if len(calls) > 0 {
			say(message.RoleInput, calls...)
		} else {
			say(message.RoleInput, message.TextContent("and tomorrow"))
		}
	}
}

func TestEachModelFamilyOnTheChatFormat(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "chat-families.json"))
	require.NoError(t, err)
	var rows []chatFamilyRow
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&rows))
	for _, row := range rows {
		t.Run(row.Name, row.run)
	}
}
