package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

// testdata/families.json has one row a model family, and one a kind of
// refusal. A row says turn by turn what the provider replies, what each request
// asks about reasoning, which items the last request carries and their ids, what
// the figaro shows, and how the turn fails. A reply is a status with an error, or a stream
// of events named in "events". A new family is a new row.
type familyTable struct {
	Events map[string]json.RawMessage `json:"events"`
	Rows   []familyRow                `json:"rows"`
}

type familyRow struct {
	Name   string                     `json:"name"`
	Model  string                     `json:"model"`
	Form   map[string]json.RawMessage `json:"form"`
	Pinned bool                       `json:"pinned"`
	Turns  []familyTurn               `json:"turns"`
}

type familyTurn struct {
	Replies []familyReply     `json:"replies"`
	Asked   []json.RawMessage `json:"asked"`
	Back    []string          `json:"back"`
	IDs     []string          `json:"ids"`
	Shown   []string          `json:"shown"`
	Fails   string            `json:"fails"`
}

type familyReply struct {
	Status int             `json:"status"`
	Error  json.RawMessage `json:"error"`
	Stream []string        `json:"stream"`
}

func (r familyReply) write(t *testing.T, w http.ResponseWriter, events map[string]json.RawMessage) {
	if r.Status != 0 {
		w.WriteHeader(r.Status)
		_, _ = fmt.Fprintf(w, `{"error":%s}`, r.Error)
		return
	}
	for _, name := range r.Stream {
		if events[name] == nil {
			t.Errorf("no event is named %q", name)
		}
		_, _ = io.WriteString(w, "data: "+string(events[name])+"\n\n")
	}
}

func shownBlocks(msgs []message.Message) []string {
	var out []string
	for _, m := range msgs {
		for _, c := range m.Content {
			if c.Type == message.ContentToolInvoke {
				out = append(out, "call "+c.ToolName)
				continue
			}
			out = append(out, string(c.Type)+" "+c.Text)
		}
	}
	return out
}

func itemsBack(t *testing.T, input json.RawMessage) (out, ids []string) {
	var items []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Role      string `json:"role"`
		Encrypted string `json:"encrypted_content"`
	}
	require.NoError(t, json.Unmarshal(input, &items))
	ids = []string{}
	for _, item := range items {
		out = append(out, strings.TrimSpace(item.Type+" "+item.Role+item.Encrypted))
		if item.ID != "" {
			ids = append(ids, item.ID)
		}
	}
	return out, ids
}

func TestEveryFamilyOnResponses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "families.json"))
	require.NoError(t, err)
	var table familyTable
	require.NoError(t, json.Unmarshal(raw, &table))
	for _, row := range table.Rows {
		t.Run(row.Name, func(t *testing.T) { row.run(t, table.Events) })
	}
}

func (row familyRow) run(t *testing.T, events map[string]json.RawMessage) {
	var requests []map[string]json.RawMessage
	var replies []familyReply
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests = append(requests, body)
		if len(replies) == 0 {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		next := replies[0]
		replies = replies[1:]
		next.write(t, w, events)
	}))
	defer server.Close()

	log, cache := newResponsesInputLog(t), arialog.NewMemLog[[]json.RawMessage]()
	p := newResponsesTestProvider(server, cache)
	p.SetTransport(row.Model, HTTP)
	settings := map[string]json.RawMessage{"system.model": json.RawMessage(fmt.Sprintf("%q", row.Model))}
	for key, value := range row.Form {
		settings[key] = value
	}
	ctx := context.Background()
	if row.Pinned {
		ctx = provider.WithSingleAttempt(ctx)
	}

	for i, turn := range row.Turns {
		if i > 0 {
			next := message.TextContent("ancora")
			if last, _ := log.PeekTail(); hasResponseToolInvoke(last.Payload.Content) {
				next = message.Content{Type: message.ContentToolResult, ToolCallID: "c1", Text: "done"}
			}
			_, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{next}}})
			require.NoError(t, err)
		}
		requests, replies = nil, turn.Replies
		bus := &responseTestBus{}
		err := p.Send(ctx, provider.SendInput{AriaID: "family", FigLog: log, Snapshot: form.FromMap(settings)}, bus)
		if turn.Fails == "" {
			require.NoError(t, err, "turn %d", i+1)
		} else {
			require.EqualError(t, err, turn.Fails, "turn %d", i+1)
		}
		require.Len(t, requests, len(turn.Replies), "turn %d: requests", i+1)
		for n, want := range turn.Asked {
			asked := map[string]json.RawMessage{}
			for _, field := range []string{"reasoning", "include"} {
				if value, ok := requests[n][field]; ok {
					asked[field] = value
				}
			}
			got, _ := json.Marshal(asked)
			require.JSONEq(t, string(want), string(got), "turn %d, request %d: what is asked", i+1, n+1)
		}
		if turn.Back != nil {
			back, ids := itemsBack(t, requests[len(requests)-1]["input"])
			require.Equal(t, turn.Back, back, "turn %d: what goes back", i+1)
			if turn.IDs != nil {
				require.Equal(t, turn.IDs, ids, "turn %d: the ids that go back", i+1)
			}
		}
		require.Equal(t, turn.Shown, shownBlocks(bus.messages), "turn %d: what is shown", i+1)

		for n, msg := range bus.messages {
			entry, err := log.Append(arialog.Entry[message.Message]{Payload: msg})
			require.NoError(t, err)
			if n < len(bus.cache) {
				_, err = cache.Append(arialog.Entry[[]json.RawMessage]{
					FigaroLT: entry.LT, Payload: bus.cache[n].Payload, Fingerprint: bus.cache[n].Fingerprint,
				})
				require.NoError(t, err)
			}
		}
	}
}
