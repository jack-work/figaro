package angelus

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

type promptRefused struct {
	cause error
	back  rpc.RefusedPrompt
}

func (e *promptRefused) Error() string {
	if e.back.Kept == "" {
		return e.cause.Error()
	}
	return fmt.Sprintf("%s; what you wrote is kept in %s", e.cause, e.back.Kept)
}

func (e *promptRefused) Unwrap() error { return e.cause }

func (e *promptRefused) onTheWire() *jkrpc.Error {
	data, _ := json.Marshal(e.back)
	return &jkrpc.Error{Code: rpc.ErrCodePromptRefused, Message: e.Error(), Data: data}
}

func (h *handlers) promptKept(id string, params json.RawMessage, cause error) error {
	var req rpc.QuaRequest
	if json.Unmarshal(params, &req) != nil {
		return cause
	}
	kept, err := h.angelus.Spool.KeepRefused(id, params)
	if err != nil {
		slog.Warn("a refused prompt could not be kept", "aria", id, "err", err)
	}
	slog.Info("prompt refused", "aria", id, "chars", len(req.Text), "images", len(req.Images), "kept", kept, "why", cause)
	return &promptRefused{cause: cause, back: rpc.RefusedPrompt{Text: req.Text, Kept: kept}}
}
