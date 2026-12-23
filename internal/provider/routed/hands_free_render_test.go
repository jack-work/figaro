package routed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/provider/anthropic"
	"github.com/jack-work/figaro/internal/store"
)

type handsFreeLoop struct {
	Calls int `json:"calls"`
	Bytes int `json:"bytes"`
}

type handsFreeRenderRow struct {
	Name         string            `json:"name"`
	Log          []message.Message `json:"log"`
	Loop         *handsFreeLoop    `json:"loop"`
	Next         []message.Message `json:"next"`
	Labels       int               `json:"labels"`
	Guidance     int               `json:"guidance"`
	NextGuidance *int              `json:"next_guidance"`
	TailContains string            `json:"tail_contains"`
}

type handsFreeWire struct {
	name, field string
	conf        string
	direct      bool
	send        bool
	marks       bool
	blocks      bool
}

var handsFreeWires = []handsFreeWire{
	{name: "anthropic", field: "messages", direct: true, marks: true, blocks: true},
	{name: "anthropic-send", field: "messages", direct: true, send: true, marks: true, blocks: true},
	{name: "messages", field: "messages", conf: `default="messages"`, blocks: true},
	{name: "chat", field: "messages", conf: `default="chat"`},
	{name: "chat-blocks", field: "messages", conf: `default="chat"`, marks: true},
	{name: "responses", field: "input", conf: `default="responses"`},
	{name: "gemini", field: "contents"},
}

const (
	handsFreeLabelTag    = `<system-reminder name="hands-free">`
	handsFreeGuidanceTag = `<system-reminder name="hands-free-reply">`
)

var cacheControlField = regexp.MustCompile(`,?"cache_control":\{[^}]*\}`)

// Defends A1-A21 on every renderer: the neutral label sits on each spoken
// block, the style guidance in each input whose newest speaker spoke, and it
// stays there: it never adds a message, and every later request begins with
// all that the one before it sent.
func TestHandsFreeRenderRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "hands_free_render.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []handsFreeRenderRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, wire := range handsFreeWires {
		for _, row := range rows {
			t.Run(wire.name+"/"+row.Name, func(t *testing.T) {
				log := row.Log
				if row.Loop != nil {
					log = spokenToolLoop(*row.Loop)
				}
				got := renderHandsFree(t, wire, log)
				typed := renderHandsFree(t, wire, typedTwin(log))
				if len(got) != len(typed) {
					t.Fatalf("%d messages, %d when typed: the guidance must not add a message", len(got), len(typed))
				}
				if n := strings.Count(stringLeaves(decoded(t, got)), handsFreeLabelTag); n != row.Labels {
					t.Errorf("%d labels, want %d", n, row.Labels)
				}
				if guided := countGuidance(t, got); guided != row.Guidance {
					t.Errorf("%d times the guidance, want %d", guided, row.Guidance)
				}
				last := got[len(got)-1]
				if row.TailContains != "" && !strings.Contains(string(last), row.TailContains) {
					t.Errorf("the newest input lost its text %q", row.TailContains)
				}
				if wire.blocks && resultsOnly(log) && topLevelText(t, last) {
					t.Errorf("a top-level text block in a results-only message: %s", last)
				}
				if wire.marks {
					checkMarks(t, got)
				}
				if len(row.Next) > 0 {
					checkNext(t, wire, log, row, got)
				}
			})
		}
	}
}

func checkMarks(t *testing.T, msgs []json.RawMessage) {
	t.Helper()
	if !bytes.Contains(msgs[len(msgs)-1], []byte(`"cache_control"`)) {
		t.Error("the tail cache marker was lost")
	}
}

func countGuidance(t *testing.T, msgs []json.RawMessage) int {
	t.Helper()
	guided := 0
	for i, m := range msgs {
		said := stringLeaves(decoded(t, []json.RawMessage{m}))
		n := strings.Count(said, handsFreeGuidanceTag)
		guided += n
		if n > strings.Count(said, handsFreeLabelTag) {
			t.Errorf("guidance in message %d without the spoken words: %s", i, m)
		}
	}
	return guided
}

func checkNext(t *testing.T, wire handsFreeWire, log []message.Message, row handsFreeRenderRow, got []json.RawMessage) {
	t.Helper()
	for n, m := range row.Next {
		if m.Role == message.RoleOutput {
			continue
		}
		next := renderHandsFree(t, wire, append(append([]message.Message(nil), log...), row.Next[:n+1]...))
		if len(next) <= len(got) {
			t.Fatalf("%d messages in the next request, %d in the one before", len(next), len(got))
		}
		for i := range got {
			if !reflect.DeepEqual(decoded(t, []json.RawMessage{unmarkedRow(got[i])}), decoded(t, []json.RawMessage{unmarkedRow(next[i])})) {
				t.Errorf("message %d changed in the next request:\n%s\n%s", i, got[i], next[i])
			}
		}
		got = next
	}
	want := row.Guidance
	if row.NextGuidance != nil {
		want = *row.NextGuidance
	}
	if n := countGuidance(t, got); n != want {
		t.Errorf("%d times the guidance in the last request, want %d", n, want)
	}
}

func spokenToolLoop(l handsFreeLoop) []message.Message {
	log := []message.Message{{Role: message.RoleInput, TurnID: 1, Content: []message.Content{{Type: message.ContentProse, Text: "list every file", HandsFree: true, Principal: "user:1000"}}}}
	for i := 1; i <= l.Calls; i++ {
		id := fmt.Sprintf("call_%d", i)
		log = append(log,
			message.Message{Role: message.RoleOutput, TurnID: 1, Content: []message.Content{{Type: message.ContentToolInvoke, ToolCallID: id, ToolName: "bash", Arguments: map[string]any{"command": "ls"}}}},
			message.Message{Role: message.RoleInput, TurnID: 1, Content: []message.Content{message.ToolResultContent(id, "bash", strings.Repeat("f", l.Bytes), false)}},
		)
	}
	return log
}

func resultsOnly(log []message.Message) bool {
	for i := len(log) - 1; i >= 0; i-- {
		if log[i].Role != message.RoleInput {
			continue
		}
		for _, c := range log[i].Content {
			if c.Type != message.ContentToolResult {
				return false
			}
		}
		return true
	}
	return false
}

func topLevelText(t *testing.T, row json.RawMessage) bool {
	var m struct {
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if json.Unmarshal(row, &m) != nil {
		return false
	}
	for _, b := range m.Content {
		if b.Type == "text" {
			return true
		}
	}
	return false
}

func typedTwin(log []message.Message) []message.Message {
	out := make([]message.Message, len(log))
	for i, m := range log {
		m.Content = append([]message.Content(nil), m.Content...)
		for j := range m.Content {
			m.Content[j].HandsFree = false
		}
		out[i] = m
	}
	return out
}

func unmarkedRow(b []byte) []byte { return cacheControlField.ReplaceAll(b, nil) }

func decoded(t *testing.T, rows []json.RawMessage) []any {
	t.Helper()
	out := make([]any, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal(r, &out[i]); err != nil {
			t.Fatalf("row %d is not JSON: %v", i, err)
		}
	}
	return out
}

func handsFreeLog(t *testing.T, log []message.Message) (*store.XwalBackend, string, arialog.Log[message.Message]) {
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
	return be, aria, figLog
}

func renderHandsFree(t *testing.T, wire handsFreeWire, log []message.Message) []json.RawMessage {
	t.Helper()
	be, aria, figLog := handsFreeLog(t, log)
	var (
		mu   sync.Mutex
		body []byte
	)
	capture := func(raw []byte) {
		mu.Lock()
		if len(raw) > 0 {
			body = raw
		}
		mu.Unlock()
	}
	in := provider.SendInput{
		AriaID: aria, FigLog: figLog, MaxTokens: 64,
		Snapshot: form.FromMap(map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}),
	}
	if wire.marks && !wire.direct {
		in.Snapshot = form.FromMap(map[string]json.RawMessage{
			"system.model":           json.RawMessage(`"m"`),
			provider.CacheMarkersKey: json.RawMessage(`"blocks"`),
		})
	}
	if wire.direct {
		a, err := anthropic.New(provider.Knobs{Model: "m", MaxTokens: 64}, staticToken("tok"),
			func(id string) (arialog.Log[[]json.RawMessage], error) { return be.OpenTranslator(id, "anthropic") })
		if err != nil {
			t.Fatal(err)
		}
		if wire.send {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				capture(raw)
				w.Header().Set("Content-Type", "text/event-stream")
			}))
			defer srv.Close()
			a.Route.BaseURL = srv.URL
			a.HTTPClient = srv.Client()
			_ = a.Send(context.Background(), in, &captureBus{})
		} else {
			_ = a.SendWithTransport(context.Background(), in, &captureBus{}, false,
				func(_ context.Context, rb *provider.RequestBody, _ http.Header) (*http.Response, error) {
					req, _ := http.NewRequest("POST", "http://x", nil)
					rb.Attach(req)
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					capture(raw)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
				})
		}
	} else {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			capture(raw)
			w.Header().Set("Content-Type", "text/event-stream")
		}))
		defer srv.Close()
		conf := "api=\"gemini\"\nbase_url=\"" + srv.URL + "\"\n"
		if wire.conf != "" {
			conf = "preset=\"gateway\"\nbase_url=\"" + srv.URL + "\"\n"
			if wire.marks {
				conf += "cache_markers=\"trusted\"\n"
			}
			conf += "[routing]\ncatalog=\"off\"\n" + wire.conf + "\n"
		}
		name := strings.ToLower("hf" + strings.NewReplacer("/", "", " ", "", ",", "", "'", "").Replace(t.Name()))
		if len(name) > 60 {
			name = name[:60]
		}
		loaded := declaredDir(t, map[string]string{name: conf})
		RegisterDeclared(loaded)
		p, err := provider.Lookup(name).Build(provider.BuildContext{OpenPresent: testPresent, Loaded: loaded, Resolver: staticToken("tok"),
			OpenTranslator: func(id, ns string) (arialog.Log[[]json.RawMessage], error) { return be.OpenTranslator(id, ns) }})
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Send(context.Background(), in, &captureBus{})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(body) == 0 {
		t.Fatalf("%s sent no request", wire.name)
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("request is not JSON: %v\n%s", err, body)
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(req[wire.field], &msgs); err != nil || len(msgs) == 0 {
		t.Fatalf("request has no %q list: %s", wire.field, body)
	}
	return msgs
}

func stringLeaves(v any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x)
			b.WriteByte(0)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}
