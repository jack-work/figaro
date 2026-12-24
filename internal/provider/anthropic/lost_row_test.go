package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

type rowDropper struct {
	*arialog.MemLog[[]json.RawMessage]
}

func (l rowDropper) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	l.MemLog.ScanRange(from, to, func(e arialog.Entry[[]json.RawMessage]) bool {
		return e.LT == 2 || yield(e)
	})
}

type wireThatWantsNoBody struct{ t *testing.T }

func (w wireThatWantsNoBody) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err == nil {
		w.t.Errorf("a whole request went out: %s", raw)
		err = errors.New("not sent")
	}
	return nil, err
}

func sendsLackingARow(t *testing.T, rows arialog.Log[[]json.RawMessage], in provider.SendInput) map[string]error {
	out := map[string]error{}
	for _, routed := range []bool{false, true} {
		a, err := New(provider.Knobs{Model: "claude-test", MaxTokens: 64}, nilResolver{},
			func(string) (arialog.Log[[]json.RawMessage], error) { return rows, nil })
		if err != nil {
			t.Fatal(err)
		}
		wire := wireThatWantsNoBody{t}
		a.HTTPClient = &http.Client{Transport: wire}
		if !routed {
			out["Send"] = a.Send(context.Background(), in, &recordingBus{})
			continue
		}
		out["SendWithTransport"] = a.SendWithTransport(context.Background(), in, &recordingBus{}, false,
			func(ctx context.Context, body *provider.RequestBody, _ http.Header) (*http.Response, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
				if err != nil {
					return nil, err
				}
				body.Attach(req)
				return wire.RoundTrip(req)
			})
	}
	return out
}

// A request that would lack a row ends the turn; no whole body leaves.
func TestARequestThatLacksARowIsNotSent(t *testing.T) {
	log := arialog.NewMemLog[message.Message]()
	for i, text := range []string{"one", "two", "three"} {
		role := message.RoleInput
		if i == 1 {
			role = message.RoleOutput
		}
		if _, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: role, Content: []message.Content{message.TextContent(text)},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	rows := rowDropper{MemLog: arialog.NewMemLog[[]json.RawMessage]()}
	in := provider.SendInput{AriaID: "aria", FigLog: log, MaxTokens: 64}
	for name, err := range sendsLackingARow(t, rows, in) {
		var lost *provider.RowsLostError
		if !errors.As(err, &lost) {
			t.Errorf("%s: the turn ends with %v, want a lost row", name, err)
		}
	}
}
