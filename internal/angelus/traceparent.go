package angelus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	figOtel "github.com/jack-work/figaro/internal/otel"
)

func (h *handlers) trustTraceparent(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != rpc.MethodQua || len(params) == 0 {
		return params, nil
	}
	var req rpc.QuaRequest
	if json.Unmarshal(params, &req) != nil || req.TraceParent == "" {
		return params, nil
	}
	if figOtel.ValidTraceParent(req.TraceParent) && (h.callerIsOwner(ctx) || callerIsDelegated(ctx)) {
		return params, nil
	}
	var wire quaWire
	if err := json.Unmarshal(params, &wire); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	wire.TraceParent = ""
	return json.Marshal(wire)
}

type quaWire struct {
	Aria string `json:"figaro_id,omitempty"`
	rpc.QuaRequest
	rpc.Caller
}

func (h *handlers) callerIsOwner(ctx context.Context) bool {
	sub, err := authz.SubjectOf(ctx)
	return err == nil && authz.OwnerCall(ctx, h.angelus.owner(), sub)
}

func callerIsDelegated(ctx context.Context) bool {
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return false
	}
	_, ok := authz.DelegatedVia(sub)
	return ok
}
