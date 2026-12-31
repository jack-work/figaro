package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/store"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/uiir"
	"github.com/jack-work/jkrpc"
)

// reader's projector has an empty tool registry: sealed IR carries the tool names.
func (h *handlers) reader() *AriaReader {
	h.readerOnce.Do(func() {
		h.readerInst = NewAriaReaderBounded(h.angelus.Backend, uiir.New(nil).Naming(h.angelus.senderName), h.angelus.UICache)
		h.readerInst.models = h.angelus.Models
		h.readerInst.liveTurns = h.liveTurns
	})
	return h.readerInst
}

func (h *handlers) liveTurns(id string) *aria.Server {
	if h.angelus.Registry == nil {
		return nil
	}
	t, ok := h.angelus.Registry.Get(id).(interface{ TurnServer() *aria.Server })
	if !ok {
		return nil
	}
	return t.TurnServer()
}

func (h *handlers) liveAgent(id string) figaro.AgentServer {
	f := h.angelus.Registry.Get(id)
	if f == nil {
		return nil
	}
	srv, _ := f.(figaro.AgentServer)
	return srv
}

func (h *handlers) readFromStore(ctx context.Context, id, method string, params json.RawMessage) (any, bool, error) {
	if isCatalogID(id) {
		return h.readCatalog(id, method, params)
	}
	r := h.reader()
	switch method {
	case rpc.MethodForm:
		// An intrinsic form is not on disk; answering with the host's own form would be a different form.
		var req rpc.FormRequest
		if len(params) > 0 {
			_ = json.Unmarshal(params, &req)
		}
		if name := req.Intrinsic; name != "" && name != figaro.IntrinsicState {
			return nil, true, &jkrpc.Error{Code: rpc.ErrCodeIntrinsicDormant, Message: fmt.Sprintf(
				"%s is dormant, so it has no %q: an intrinsic form is live-only state and is "+
					"never written to disk. Wake it (send it something) or read its bound form instead",
				id, name)}
		}
		origin := store.Origin{Principal: authz.PrincipalText(authz.PrincipalOf(ctx)), Client: req.Client}
		var lastSeq uint64
		if req.Client != "" {
			var err error
			if lastSeq, err = h.angelus.Backend.FormLastSeq(id, origin.Principal, origin.Client); err != nil {
				return nil, true, err
			}
		}
		since, err := r.FormSince(id, req.Since)
		if err != nil {
			return nil, true, err
		}
		resp := figaro.FormResponseOf(since, "")
		resp.LastSeq, resp.Origin = lastSeq, origin.Tag()
		return resp, true, nil

	case rpc.MethodContext:
		msgs, metrics, err := r.Context(id)
		if err != nil {
			return nil, true, err
		}
		out := make([]any, len(msgs))
		for i, m := range msgs {
			out[i] = m
		}
		return rpc.ContextResponse{Messages: out, Metrics: metrics}, true, nil

	case rpc.MethodRead:
		var req rpc.ReadRequest
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, true, err
			}
		}
		bound := req.Until
		if req.Backward {
			bound = req.Floor
		}
		page, err := r.Page(id, req.At, bound, h.angelus.Settings.ClampPageBudget(req.Limit), req.Backward)
		if err != nil {
			return nil, true, err
		}
		return page, true, nil
	}
	return nil, false, nil
}

// routeRead is the only router: a live agent answers for itself (it holds
// the in-flight turn the store does not); a dormant aria is read without waking.
func (h *handlers) routeRead(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	if err := rpc.ValidateAriaID(id); err != nil {
		return nil, err
	}
	if b, ok := h.angelus.Backend.(interface{ IsHusk(string) bool }); ok && b.IsHusk(id) {
		return nil, fmt.Errorf("%s: no such figaro", id)
	}
	srv := h.liveAgent(id)
	if srv != nil && (method != rpc.MethodRead || agentHydrated(srv)) {
		return srv.Handle(ctx, method, params)
	}
	v, ok, err := h.readFromStore(ctx, id, method, params)
	if srv = h.liveAgent(id); srv != nil && agentHydrated(srv) {
		return srv.Handle(ctx, method, params)
	}
	if !ok {
		return nil, fmt.Errorf("%s: not a read", method)
	}
	return v, err
}

func (h *handlers) ariaRead(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.IRRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("aria.read: parse params: %w", err)
		}
	}
	if req.FigaroID == "" {
		return nil, errors.New("aria.read: empty figaro_id")
	}

	log, err := h.angelus.Backend.OpenFigIR(req.FigaroID)
	if err != nil {
		return nil, fmt.Errorf("aria.read: open: %w", err)
	}

	limit := req.Limit
	if limit <= 0 || limit > ariaReadHardCap {
		limit = ariaReadHardCap
	}

	// Before takes precedence over From.
	if req.Before > 0 {
		selected, total := log.ReadPage(0, req.Before, limit)
		deltas := h.ariaReadDeltas(log, req.FigaroID, selected)
		entries := make([]rpc.IREntry, len(selected))
		for i, e := range selected {
			raw, _ := json.Marshal(e.Payload)
			entries[i] = rpc.IREntry{LT: e.LT, Payload: raw, FormDeltas: deltas[e.LT]}
		}
		var nextBefore uint64
		if len(selected) > 0 {
			nextBefore = selected[0].LT
		}
		return &rpc.IRResponse{Entries: entries, Total: total, NextFrom: nextBefore}, nil
	}

	selected, total := log.ReadPage(req.From, 0, limit+1)
	page := selected
	if len(page) > limit {
		page = page[:limit]
	}
	deltas := h.ariaReadDeltas(log, req.FigaroID, page)
	out := make([]rpc.IREntry, 0, len(page))
	for _, e := range page {
		raw, mErr := json.Marshal(e.Payload)
		if mErr != nil {
			return nil, fmt.Errorf("aria.read: marshal LT=%d: %w", e.LT, mErr)
		}
		out = append(out, rpc.IREntry{LT: e.LT, Payload: raw, FormDeltas: deltas[e.LT]})
	}
	var nextFrom uint64
	if len(selected) > limit {
		nextFrom = selected[limit].LT
	}
	return rpc.IRResponse{
		Entries:  out,
		Total:    total,
		NextFrom: nextFrom,
	}, nil
}

// ariaReadDeltas seeds cursors from the record preceding the page; a zero
// seed over-attributes everything before the page to its first record.
func (h *handlers) ariaReadDeltas(log arialog.Log[message.Message], figaroID string, page []arialog.Entry[message.Message]) map[uint64]map[string]livedoc.FormDelta {
	fb, ok := h.angelus.Backend.(formdelta.Backend)
	if !ok || len(page) == 0 {
		return nil
	}
	seed := formdelta.Seed{}
	if prev, _ := log.ReadPage(0, page[0].LT, 1); len(prev) > 0 {
		seed = formdelta.SeedFrom(prev[len(prev)-1])
	}
	return formdelta.PerRecordFrom(fb, figaroID, seed, page)
}

func (h *handlers) modelsWant(_ context.Context, params json.RawMessage) (any, error) {
	var req rpc.ModelsWantRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("%s: parse params: %w", rpc.MethodModelsWant, err)
	}
	h.angelus.Models.Want(req.Provider, req.Model)
	return rpc.ModelsWantResponse{OK: true}, nil
}

const modelsRefreshWait = modelcat.DefaultFetchTimeout + 5*time.Second

func (h *handlers) modelsRefresh(ctx context.Context, params json.RawMessage) (any, error) {
	var req rpc.ModelsRefreshRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("%s: parse params: %w", rpc.MethodModelsRefresh, err)
		}
	}
	if !req.Wait {
		h.angelus.Models.Kick(req.Providers...)
		return rpc.ModelsRefreshResponse{}, nil
	}
	wait, cancel := context.WithTimeout(ctx, modelsRefreshWait)
	defer cancel()
	err := h.angelus.Models.Refresh(wait, req.Providers...)
	return rpc.ModelsRefreshResponse{Done: err == nil}, nil
}
