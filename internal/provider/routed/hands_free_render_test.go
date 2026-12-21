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
	Guidance     bool              `json:"guidance"`
	MaxMissRatio float64           `json:"max_miss_ratio"`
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
// block, the style guidance only on the newest input of a turn whose newest
// speaker spoke, the guidance never adds a message, never carries a cache
// marker, and costs the next request about one message of shared prefix.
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
				var at []int
				for i, m := range got {
					if strings.Contains(stringLeaves(decoded(t, []json.RawMessage{m})), handsFreeGuidanceTag) {
						at = append(at, i)
					}
				}
				switch {
				case !row.Guidance && len(at) > 0:
					t.Errorf("guidance in messages %v, want none", at)
				case row.Guidance && (len(at) != 1 || at[0] != len(got)-1):
					t.Errorf("guidance in messages %v, want only the last (%d)", at, len(got)-1)
				}
				last := got[len(got)-1]
				if row.TailContains != "" && !strings.Contains(string(last), row.TailContains) {
					t.Errorf("the newest input lost its text %q", row.TailContains)
				}
				if wire.blocks && resultsOnly(log) && topLevelText(t, last) {
					t.Errorf("a top-level text block in a results-only message: %s", last)
				}
				if wire.marks {
					checkMarks(t, got, row.Guidance)
				}
				if len(row.Next) > 0 {
					checkNext(t, wire, log, row, got)
				}
			})
		}
	}
}

func checkMarks(t *testing.T, msgs []json.RawMessage, guided bool) {
	t.Helper()
	marked := 0
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if _, ok := x["cache_control"]; ok {
				marked++
				if strings.Contains(stringLeaves(x), handsFreeGuidanceTag) {
					t.Errorf("a cache marker sits on the guided block")
				}
			}
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(decoded(t, msgs))
	if guided && marked == 0 {
		t.Error("the tail cache marker was lost")
	}
}

func checkNext(t *testing.T, wire handsFreeWire, log []message.Message, row handsFreeRenderRow, got []json.RawMessage) {
	t.Helper()
	next := renderHandsFree(t, wire, append(append([]message.Message(nil), log...), row.Next...))
	if !bytes.Equal(unmarkedRow(got[0]), unmarkedRow(next[0])) {
		t.Errorf("the spoken block changed in the next request:\n%s\n%s", got[0], next[0])
	}
	if strings.Contains(stringLeaves(decoded(t, next)), handsFreeGuidanceTag) {
		t.Error("the next, typed turn still carries the guidance")
	}
	a, b := unmarkedRow(joinRows(got)), unmarkedRow(joinRows(next))
	shared := 0
	for shared < len(a) && shared < len(b) && a[shared] == b[shared] {
		shared++
	}
	miss := len(a) - shared
	if limit := len(unmarkedRow(got[len(got)-1])); miss >= limit {
		t.Errorf("%d bytes stop being a shared prefix, more than the guided message (%d)", miss, limit)
	}
	if row.MaxMissRatio > 0 && float64(miss) > row.MaxMissRatio*float64(len(a)) {
		t.Errorf("%d of %d bytes stop being a shared prefix, over %.2f", miss, len(a), row.MaxMissRatio)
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

func joinRows(rows []json.RawMessage) []byte {
	out := make([][]byte, len(rows))
	for i, r := range rows {
		out[i] = r
	}
	return bytes.Join(out, []byte(","))
}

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
