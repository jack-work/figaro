package angelus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func (h *handlers) refuseCastWithoutGrant(ctx context.Context, role string) error {
	if err := h.allowed(ctx, rpc.VerbCast, authz.Aria(role)); err != nil {
		return h.shadowKeyGrants(ctx, fmt.Errorf("cast: %w", err))
	}
	f := authz.FigaroOf(ctx)
	if f == "" || h.roleHeld(role) {
		return nil
	}
	if p := h.angelus.Policies; p != nil {
		if sub, err := authz.SubjectOf(ctx); err == nil && p.WrittenGrant(sub, f, rpc.VerbCast, authz.Aria(role)) {
			return nil
		}
	}
	return h.shadowKeyGrants(ctx, fmt.Errorf("cast: %s is held by nobody, and figaro %s takes an empty seat only with cast written in its system.scopes (cast:%s or cast:*)", role, f, role))
}

func (h *handlers) roleHeld(role string) bool {
	snap, err := h.angelus.Backend.FormState(role)
	if err != nil {
		return false
	}
	target := snap.Lookup("target-aria")
	return target != nil && *target != ""
}

func (h *handlers) refuseSucceedWithoutGrant(ctx context.Context, roles ...string) error {
	for _, role := range roles {
		if err := h.allowed(ctx, rpc.VerbSucceed, authz.Aria(role)); err != nil {
			return h.shadowKeyGrants(ctx, fmt.Errorf("succeed: %w", err))
		}
	}
	return nil
}

func (h *handlers) withholdCastStudyWithoutRead(ctx context.Context, holder string, params json.RawMessage) context.Context {
	var req rpc.CastRequest
	if json.Unmarshal(params, &req) != nil || req.FormID == "" {
		return ctx
	}
	p := h.angelus.Policies
	if p == nil {
		return ctx
	}
	sub, err := authz.SubjectOf(ctx)
	if err != nil || p.Figaro(holder).AllowWhole(sub, rpc.VerbRead, authz.Aria(req.FormID)) {
		return ctx
	}
	why := fmt.Sprintf("%s may not read all of %s, so the cast does not study it", holder, req.FormID)
	if !p.Enforces(authz.KeyGrants) {
		p.WouldRefuse(authz.KeyGrants, why)
		return ctx
	}
	return authz.WithCastStudyWithheld(ctx, why)
}
