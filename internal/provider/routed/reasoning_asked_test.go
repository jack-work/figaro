package routed

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

// The catalog knows gpt-4.1 does not reason; asking it anyway costs a refused
// request, and a gateway that hides the refusal's field would fail for good.
func TestAModelTheCatalogSaysDoesNotReasonIsNotAsked(t *testing.T) {
	asked := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt-4.1","supported_endpoints":["/responses"],"supports_reasoning":false},{"id":"gpt-6-luna","supported_endpoints":["/responses"],"supports_reasoning":true}]}`)
			return
		}
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, summary := body["reasoning"]
		_, encrypted := body["include"]
		asked[string(body["model"])] = summary || encrypted
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"si"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	p := gatewayAt(t, "reasoning-asked", "preset=\"gateway\"\nbase_url=\""+server.URL+"/v1\"\n")
	p.translators = func(string, string) (arialog.Log[[]json.RawMessage], error) {
		return arialog.NewMemLog[[]json.RawMessage](), nil
	}
	for _, model := range []string{"gpt-4.1", "gpt-6-luna"} {
		log := arialog.NewMemLog[message.Message]()
		_, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("ciao")}}})
		require.NoError(t, err)
		settings := form.FromMap(map[string]json.RawMessage{"system.model": json.RawMessage(`"` + model + `"`)})
		require.NoError(t, p.Send(context.Background(), provider.SendInput{AriaID: model, FigLog: log, Snapshot: settings}, nullBus{}))
	}
	require.Equal(t, map[string]bool{`"gpt-4.1"`: false, `"gpt-6-luna"`: true}, asked)
}
