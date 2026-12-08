package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
)

var errWakeWhileDraining = fmt.Errorf("%w; no aria wakes while the daemon drains", figaro.ErrStopping)

func (h *handlers) restoreOrSeat(ctx context.Context, id, wokeBy string) (any, error) {
	f, err := h.restoreByID(ctx, id, wokeBy)
	if !errors.Is(err, errWakeWhileDraining) || h.angelus.Spool == nil {
		return f, err
	}
	return h.angelus.Spool.Seat(id), nil
}

func (h *handlers) holdQuaWhileDraining(ctx context.Context, id string, params json.RawMessage) (any, bool, error) {
	if !h.angelus.draining() {
		return nil, false, nil
	}
	if f := h.angelus.Registry.Get(id); f != nil {
		srv, ok := f.(figaro.AgentServer)
		if !ok {
			return nil, true, errWakeWhileDraining
		}
		v, err := srv.Handle(ctx, rpc.MethodQua, params)
		return v, true, err
	}
	if n, ok := h.angelus.Backend.NodeLink(id); !ok || n.Kind != store.KindConversation {
		return nil, false, nil
	}
	if snap, err := h.angelus.Backend.FormState(id); err != nil || form.IsLog(snap) || h.angelus.Spool == nil {
		return nil, true, errWakeWhileDraining
	}
	if err := h.refuseHeldFormChange(ctx, params); err != nil {
		return nil, true, err
	}
	if err := h.angelus.Spool.Seat(id).HoldQua(params, authz.PrincipalText(authz.PrincipalOf(ctx))); err != nil {
		return nil, true, err
	}
	slog.Info("a prompt for a dormant aria waits in its spool for the next daemon", "aria", id)
	return rpc.QuaResponse{OK: true, Active: true}, true, nil
}

type heldParty struct {
	figaro.HeldSeat
	backend store.Backend
}

func (p heldParty) ApplySuccession(patch form.Patch) error {
	_, err := p.backend.ApplyFormWrite(p.ID(), store.FormWrite{Patch: patch, Intent: store.Ensure})
	return err
}

func (p heldParty) RetireSucceeded(time.Duration, string) error { return errWakeWhileDraining }

func (p heldParty) Drop(string) ([]string, error) { return nil, errWakeWhileDraining }

func (h *handlers) refuseHeldFormChange(ctx context.Context, params json.RawMessage) error {
	if c := h.callerKeysOf(ctx); c.owns && !c.boxed {
		if _, delegated := delegatedVia(ctx); !delegated {
			return nil
		}
	}
	var req rpc.QuaRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return err
	}
	if req.Form == nil || ((req.Form.Patch == nil || req.Form.Patch.IsIdentity()) && len(contextWrites(req.Form.Context)) == 0 && len(req.Form.Outfits) == 0) {
		return nil
	}
	return fmt.Errorf("%w; the daemon is draining, and a prompt that changes the form is held only from the owner: send it again after the restart", figaro.ErrStopping)
}
