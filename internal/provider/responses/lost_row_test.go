package responses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/coder/websocket"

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

func sendsLackingARow(t *testing.T, rows arialog.Log[[]json.RawMessage], in provider.SendInput) map[string]error {
	p := New(provider.Knobs{Model: "gpt-5.6-terra", MaxTokens: 64}, &staticResponseTokenSource{token: "test-token"}, testConfig,
		func(string) (arialog.Log[[]json.RawMessage], error) { return rows, nil })
	p.dial = func(ctx context.Context, _ string, _ http.Header) (*websocket.Conn, error) {
		if ctx.Err() == nil {
			t.Error("the socket was opened for a request that lacks a row")
		}
		return nil, errors.New("not dialed")
	}
	return map[string]error{"Send": p.Send(context.Background(), in, &responseTestBus{})}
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
