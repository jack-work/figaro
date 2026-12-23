package routed

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/stretchr/testify/require"
)

const thinkingRefusal = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature` in `thinking`" + ` block. The block is bound to a different conversation."}}`

// An auto route may send one request a turn. The refused turn fails, asks no
// other route and says what to do; the next one leaves the thinking out.
func TestAnAutoRouteLosesOneTurnToRefusedThinking(t *testing.T) {
	kept := &provider.RowsMemory{}
	t.Run("awake", func(t *testing.T) {
		anAutoRouteAfterRefusedThinking(t, func() *provider.RowsMemory { return kept })
	})
	t.Run("asleep after each turn", func(t *testing.T) {
		anAutoRouteAfterRefusedThinking(t, func() *provider.RowsMemory { return &provider.RowsMemory{} })
	})
}

func anAutoRouteAfterRefusedThinking(t *testing.T, memory func() *provider.RowsMemory) {
	raw, err := os.ReadFile("testdata/runtime-auto.json")
	require.NoError(t, err)
	var fixture struct {
		Catalog json.RawMessage `json:"catalog"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			w.Write(fixture.Catalog)
			return
		}
		body, _ := io.ReadAll(r.Body)
		paths = append(paths, r.URL.Path)
		if bytes.Contains(body, []byte(`"signature":"bound elsewhere"`)) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, thinkingRefusal)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, messagesSSE)
	}))
	defer srv.Close()
	p := gatewayAt(t, "auto-refused-thinking", "preset = \"gateway\"\nbase_url = \""+srv.URL+"\"\n")
	_, err = p.Models(context.Background())
	require.NoError(t, err)
	backend, id := store.NewTestAria(t, "auto-refused", message.Patch{})
	p.translators = func(aria, namespace string) (arialog.Log[[]json.RawMessage], error) {
		return backend.OpenTranslator(aria, namespace)
	}
	log, err := backend.OpenFigIR(id)
	require.NoError(t, err)
	messages, err := p.messagesBackend()
	require.NoError(t, err)
	rows, err := backend.OpenTranslator(id, p.spec.namespace(Messages))
	require.NoError(t, err)
	say := func(role message.Role, text, row string) {
		e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: role, Content: []message.Content{message.TextContent(text)}}})
		require.NoError(t, err)
		if row != "" {
			_, err = rows.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: e.LT, Payload: []json.RawMessage{json.RawMessage(row)}, Fingerprint: messages.Fingerprint()})
			require.NoError(t, err)
		}
	}
	for _, e := range log.Read() {
		if e.Payload.Role != message.RoleGenesis {
			_, err = rows.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: e.LT, Payload: []json.RawMessage{}, Fingerprint: messages.Fingerprint()})
			require.NoError(t, err)
		}
	}
	say(message.RoleInput, "one", `{"role":"user","content":[{"type":"text","text":"one"}]}`)
	say(message.RoleOutput, "two", `{"role":"assistant","content":[{"type":"thinking","thinking":"why","signature":"bound elsewhere"},{"type":"text","text":"two"}]}`)

	turn := func(text string) error {
		say(message.RoleInput, text, "")
		return p.Send(context.Background(), provider.SendInput{AriaID: id, FigLog: log, MaxTokens: 64, RowsMemory: memory(),
			Snapshot: form.FromMap(map[string]json.RawMessage{"system.model": json.RawMessage(`"fable-sol@auto"`)})}, &captureBus{})
	}
	err = turn("three")
	require.ErrorContains(t, err, "bound to a different conversation")
	require.ErrorContains(t, err, "the next turn leaves out the earlier thinking")
	require.True(t, provider.ReplayForbidden(err))
	require.Len(t, paths, 1)
	require.NoError(t, turn("four"))
	require.Len(t, paths, 2)
	require.False(t, slices.ContainsFunc(paths, func(path string) bool { return !strings.HasSuffix(path, "/messages") }), "other routes were asked: %v", paths)
}
