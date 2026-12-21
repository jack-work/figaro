package routed

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type handsFreeRenderRow struct {
	Name     string            `json:"name"`
	Log      []message.Message `json:"log"`
	Labels   int               `json:"labels"`
	Guidance bool              `json:"guidance"`
}

var handsFreeWires = []struct {
	transport, field string
}{
	{"messages", "messages"},
	{"chat", "messages"},
	{"responses", "input"},
	{"gemini", "contents"},
}

const (
	handsFreeLabelTag    = `<system-reminder name="hands-free">`
	handsFreeGuidanceTag = `<system-reminder name="hands-free-reply">`
)

// Defends A1-A14, A17, A19 and A20 on every renderer: the neutral label sits
// on each spoken block, the style guidance only on the newest input of a turn
// whose newest speaker spoke, and the guidance never adds a message.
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
			t.Run(wire.transport+"/"+row.Name, func(t *testing.T) {
				got := renderHandsFree(t, wire.transport, wire.field, row.Log)
				typed := renderHandsFree(t, wire.transport, wire.field, typedTwin(row.Log))
				if len(got) != len(typed) {
					t.Fatalf("%d messages, %d when typed: the guidance must not add a message", len(got), len(typed))
				}
				if n := strings.Count(stringLeaves(got), handsFreeLabelTag); n != row.Labels {
					t.Errorf("%d labels, want %d", n, row.Labels)
				}
				var at []int
				for i, m := range got {
					if strings.Contains(stringLeaves([]any{m}), handsFreeGuidanceTag) {
						at = append(at, i)
					}
				}
				switch {
				case !row.Guidance && len(at) > 0:
					t.Errorf("guidance in messages %v, want none", at)
				case row.Guidance && (len(at) != 1 || at[0] != len(got)-1):
					t.Errorf("guidance in messages %v, want only the last (%d)", at, len(got)-1)
				}
				if strings.Count(stringLeaves(got), provider.HandsFreeStyle) > 1 {
					t.Error("the style text was rendered twice")
				}
			})
		}
	}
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

func renderHandsFree(t *testing.T, transport, field string, log []message.Message) []any {
	t.Helper()
	var (
		mu   sync.Mutex
		body []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		if len(raw) > 0 {
			body = raw
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer srv.Close()
	name := "hf" + strings.NewReplacer("/", "", " ", "", ",", "").Replace(t.Name())
	if len(name) > 60 {
		name = name[:60]
	}
	conf := "preset=\"gateway\"\nbase_url=\"" + srv.URL + "\"\n[routing]\ncatalog=\"off\"\ndefault=\"" + transport + "\"\n"
	if transport == "gemini" {
		conf = "api=\"gemini\"\nbase_url=\"" + srv.URL + "\"\n"
	}
	loaded := declaredDir(t, map[string]string{strings.ToLower(name): conf})
	RegisterDeclared(loaded)
	be, aria := store.NewTestAria(t, "d", message.Patch{})
	p, err := provider.Lookup(strings.ToLower(name)).Build(provider.BuildContext{OpenPresent: testPresent, Loaded: loaded, Resolver: staticToken("tok"),
		OpenTranslator: func(id, ns string) (arialog.Log[[]json.RawMessage], error) { return be.OpenTranslator(id, ns) }})
	if err != nil {
		t.Fatal(err)
	}
	figLog, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range log {
		if _, err := figLog.Append(arialog.Entry[message.Message]{Payload: m}); err != nil {
			t.Fatal(err)
		}
	}
	_ = p.Send(context.Background(), provider.SendInput{
		AriaID: aria, FigLog: figLog, MaxTokens: 64,
		Snapshot: form.FromMap(map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}),
	}, &captureBus{})
	mu.Lock()
	defer mu.Unlock()
	if len(body) == 0 {
		t.Fatalf("%s sent no request", transport)
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("request is not JSON: %v\n%s", err, body)
	}
	msgs, ok := req[field].([]any)
	if !ok {
		t.Fatalf("request has no %q list: %s", field, body)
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
