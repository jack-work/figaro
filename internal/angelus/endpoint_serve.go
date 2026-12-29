package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

const endpointRequestsInFlight = 32

func serveRequests(ctx context.Context, conn *jkrpc.Conn, handlers map[string]jkrpc.HandlerFunc) error {
	slots := make(chan struct{}, endpointRequestsInFlight)
	for {
		msg, err := conn.Recv()
		var badField *json.UnmarshalTypeError
		if errors.As(err, &badField) {
			_ = conn.Send(jkrpc.Message{JSONRPC: "2.0",
				Error: &jkrpc.Error{Code: -32600, Message: fmt.Sprintf("invalid request: %s must be %s", badField.Field, badField.Type)}})
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("recv: %w", err)
		}
		rpc.Protocol1RecordHello(ctx, msg.Method, msg.Params)
		if !msg.IsRequest() {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		go func(msg jkrpc.Message) {
			defer func() { <-slots }()
			answerEndpoint(ctx, conn, handlers, msg)
		}(msg)
	}
}

func answerEndpoint(ctx context.Context, conn *jkrpc.Conn, handlers map[string]jkrpc.HandlerFunc, msg jkrpc.Message) {
	handler, ok := handlers[msg.Method]
	if !ok {
		_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: msg.ID,
			Error: &jkrpc.Error{Code: -32601, Message: fmt.Sprintf("method not found: %s", msg.Method)}})
		return
	}
	result, err := handler(ctx, msg.Params)
	if err != nil {
		jerr, typed := err.(*jkrpc.Error)
		if !typed {
			jerr = &jkrpc.Error{Code: -32000, Message: err.Error()}
			if errors.Is(err, store.ErrFormMoved) {
				jerr.Code = rpc.ErrCodeFormMoved
			}
		}
		if refused := (*promptRefused)(nil); errors.As(err, &refused) {
			jerr = refused.onTheWire()
		}
		_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: msg.ID, Error: jerr})
		return
	}
	raw, err := json.Marshal(result)
	if err != nil {
		_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: msg.ID,
			Error: &jkrpc.Error{Code: -32603, Message: "failed to marshal result"}})
		return
	}
	_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: msg.ID, Result: raw})
}
