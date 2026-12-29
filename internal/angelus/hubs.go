package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

type hubs struct {
	mu sync.Mutex
	m  map[string]*ariaHub
}

func newHubs() *hubs { return &hubs{m: map[string]*ariaHub{}} }

func (hs *hubs) get(id string) *ariaHub {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.m[id]
}

func (hs *hubs) putIfAbsent(id string, hb *ariaHub) *ariaHub {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if prior := hs.m[id]; prior != nil {
		prior.used = time.Now()
		return prior
	}
	hb.used = time.Now()
	hs.m[id] = hb
	return nil
}

func (hs *hubs) use(id string) *ariaHub {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hb := hs.m[id]
	if hb != nil {
		hb.used = time.Now()
	}
	return hb
}

func (hs *hubs) enter(hb *ariaHub) (leave func()) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hb.requests++
	return func() {
		hs.mu.Lock()
		defer hs.mu.Unlock()
		hb.requests--
		hb.used = time.Now()
	}
}

func (hs *hubs) closeUnusedSince(when time.Time) int {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	closed := 0
	for id, hb := range hs.m {
		if hb.requests == 0 && hb.used.Before(when) && !isCatalogID(id) && hb.closeIfAlone() {
			delete(hs.m, id)
			closed++
		}
	}
	return closed
}

func (hs *hubs) drop(id string) *ariaHub {
	hs.mu.Lock()
	hb := hs.m[id]
	delete(hs.m, id)
	hs.mu.Unlock()
	return hb
}

func (hs *hubs) all() []*ariaHub {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := make([]*ariaHub, 0, len(hs.m))
	for _, hb := range hs.m {
		out = append(out, hb)
	}
	return out
}

func (hs *hubs) ids() []string {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := make([]string, 0, len(hs.m))
	for id := range hs.m {
		out = append(out, id)
	}
	return out
}

// closeAll is for daemon shutdown only.
func (hs *hubs) closeAll() {
	for _, hb := range hs.all() {
		hb.Close()
	}
}

func (h *handlers) hubFor(id string) *ariaHub {
	if hb := h.angelus.Hubs.use(id); hb != nil {
		return hb
	}
	hb := newAriaHub(id)
	hb.wake = h.wakeForHub
	hb.read = h.readFromStore
	hb.write = h.writeForHub
	hb.dress = func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		return h.dressParams(ctx, method, id, params)
	}
	hb.access = h.formAccess
	hb.view = formViewOf
	if h.angelus.Backend != nil {
		if n, ok := h.angelus.Backend.NodeLink(id); ok {
			hb.kind = n.Kind
		}
	}
	if isCatalogID(id) {
		hb.kind = kindFormNode
		hb.wake = nil
	}

	if prior := h.angelus.Hubs.putIfAbsent(id, hb); prior != nil {
		return prior
	}
	slog.Debug("aria endpoint open", "aria", id)
	return hb
}

// bindAgentToHub returns the unbind; running it leaves the endpoint standing.
func (h *handlers) bindAgentToHub(id string, agent subscribableAgent) func() {
	return h.hubFor(id).bind(agent)
}

// writeForHub lands mutations on a dormant aria or an unbound form without
// an agent; it is the only path that can patch provider keys into a naked figaro.
func (h *handlers) writeForHub(ctx context.Context, id, method string, params json.RawMessage) (any, bool, error) {
	if isCatalogID(id) {
		return nil, true, fmt.Errorf("%s is a catalog: it is read-only", id)
	}
	switch method {
	case rpc.MethodQua:
		return h.holdQuaWhileDraining(ctx, id, params)
	case rpc.MethodSet:
	case rpc.MethodStudy, rpc.MethodDrop:
		var req rpc.StudyRequest
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, true, err
			}
		}
		if req.FormID == "" && method == rpc.MethodStudy {
			snap, err := h.angelus.Backend.FormState(id)
			if err != nil {
				return nil, true, err
			}
			return rpc.StudyResponse{OK: true, Studies: figaro.StudiesFromSnapshot(snap)}, true, nil
		}
		studies, err := h.studyForHub(id, req.FormID, req.Keys, method == rpc.MethodDrop)
		if err != nil {
			return nil, true, err
		}
		return rpc.StudyResponse{OK: true, Studies: studies}, true, nil
	case rpc.MethodCast:
		var req rpc.CastRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, true, err
		}
		res, err := h.castForHub(ctx, id, req)
		if err != nil {
			return nil, true, err
		}
		return res, true, nil
	default:
		return nil, false, nil
	}
	var req rpc.SetRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, true, err
	}
	if req.Patch.IsIdentity() {
		v, _ := h.angelus.Backend.FormVersion(id)
		return rpc.SetResponse{OK: true, Outcome: rpc.OutcomeUnchanged, Version: v}, true, nil
	}
	intent := store.Ensure
	if req.Assert {
		intent = store.Assert
	}
	origin := store.Origin{Principal: authz.PrincipalText(authz.PrincipalOf(ctx)), Client: req.Client, Seq: req.Seq, Aria: authz.FigaroOf(ctx)}
	v, err := h.angelus.Backend.ApplyFormWrite(id, store.FormWrite{
		Patch: req.Patch, IfVersion: req.IfVersion, Intent: intent,
		Origin: origin,
	})
	if errors.Is(err, store.ErrFormUnavailable) {
		return nil, true, &jkrpc.Error{Code: rpc.ErrCodeFormUnavailable, Message: err.Error()}
	}
	if err != nil {
		return nil, true, err
	}
	version, applied := v.Version, v.Applied
	if v.Duplicate {
		return rpc.SetResponse{OK: true, Outcome: rpc.OutcomeDuplicate, Version: version}, true, nil
	}
	if applied.IsIdentity() {
		return rpc.SetResponse{OK: true, Outcome: rpc.OutcomeUnchanged, Version: version}, true, nil
	}
	if hb := h.angelus.Hubs.get(id); hb != nil {
		_ = hb.Notify(rpc.MethodFormDelta, rpc.FormDelta{
			Schema: rpc.FormDeltaSchema, AriaID: id, Version: version,
			Patch: applied, At: time.Now().UnixMilli(),
			Origin: origin.Tag(), Seq: req.Seq,
		})
	}
	return rpc.SetResponse{OK: true, Applied: applied, Set: appliedKeys(applied, false), Remove: appliedKeys(applied, true), Outcome: rpc.OutcomeApplied, Version: version}, true, nil
}

func (h *handlers) wakeForHub(ctx context.Context, id, method string) (figaro.AgentServer, error) {
	f, err := h.restoreByID(ctx, id, method)
	if err != nil {
		return nil, err
	}
	srv, _ := f.(figaro.AgentServer)
	return srv, nil
}

func (h *handlers) withholdAppliedFromNonReaders(ctx context.Context, id string, v any) any {
	r, ok := v.(rpc.SetResponse)
	if !ok || r.Applied.IsIdentity() || h.allowed(ctx, rpc.VerbRead, authz.Aria(id)) == nil {
		return v
	}
	r.Applied = rpc.FormPatch{}
	return r
}

func appliedKeys(p form.Patch, removals bool) []string {
	var out []string
	for _, e := range p.Entries() {
		if e.IsRemoval() == removals {
			out = append(out, e.Key)
		}
	}
	return out
}
