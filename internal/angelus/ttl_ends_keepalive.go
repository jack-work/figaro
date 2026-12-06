package angelus

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) endKeepaliveWithAnotherFigarosTTL(ctx context.Context, method, id string, params json.RawMessage) (json.RawMessage, error) {
	if method != rpc.MethodSet {
		return params, nil
	}
	c := h.callerKeysOf(ctx)
	if c.tool == "" || c.tool == id {
		return params, nil
	}
	var req rpc.SetRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return params, err
	}
	e, ok := req.Patch.Entry(store.SystemTTLKey)
	if !ok || e.IsRemoval() {
		return params, nil
	}
	if ttl, err := store.ParseTTL(strings.TrimSpace(lifetimeText(e.New))); err != nil || ttl <= 0 {
		return params, nil
	}
	if _, named := req.Patch.Entry(store.SystemKeepaliveKey); named {
		return params, nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return params, err
	}
	if _, held := snap.Get(store.SystemKeepaliveKey); held {
		return params, nil
	}
	zero := form.Build(snap, map[string]json.RawMessage{store.SystemKeepaliveKey: json.RawMessage(`"0"`)}, nil)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(params, &fields); err != nil {
		return params, err
	}
	patch, err := json.Marshal(form.Merge(req.Patch, zero))
	if err != nil {
		return params, err
	}
	fields["patch"] = patch
	return json.Marshal(fields)
}
