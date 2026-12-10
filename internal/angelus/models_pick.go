package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) modelsPick(ctx context.Context, params json.RawMessage) (any, error) {
	var req rpc.ModelsPickRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if err := rpc.ValidateAriaID(req.FigaroID); err != nil {
		return nil, err
	}
	f := h.catalog(models.FormID)
	if f == nil {
		return nil, fmt.Errorf("models pick: this daemon keeps no models catalog")
	}
	snap, _ := f.Snapshot()
	e, ok := models.Lookup(snap, req.Provider, req.Model)
	if !ok || e.Hidden {
		return nil, fmt.Errorf("models pick: %s has no listed model %q", req.Provider, req.Model)
	}
	if err := h.refusePickOffAnAria(req.FigaroID); err != nil {
		return nil, err
	}
	if err := h.refuseDelegatedPickBeyondAllowance(ctx, req.FigaroID, req.Provider); err != nil {
		return nil, err
	}
	set := map[string]json.RawMessage{}
	for k, v := range map[string]string{models.ProviderKey: req.Provider, models.ModelKey: req.Model} {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		set[k] = raw
	}
	raw, err := json.Marshal(rpc.SetRequest{Patch: form.Build(form.Snapshot{}, set, nil)})
	if err != nil {
		return nil, err
	}
	withAria, err := rpc.WithAria(raw, req.FigaroID)
	if err != nil {
		return nil, err
	}
	if _, err := h.ariaMethod(rpc.MethodSet)(context.WithValue(ctx, pickingModel{}, true), withAria); err != nil {
		return nil, fmt.Errorf("models pick: %w", err)
	}
	return rpc.ModelsPickResponse{Provider: req.Provider, Model: req.Model}, nil
}

type pickingModel struct{}

func delegatedModelPick(ctx context.Context, key string) bool {
	picking, _ := ctx.Value(pickingModel{}).(bool)
	if !picking || (key != models.ProviderKey && key != models.ModelKey) {
		return false
	}
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return false
	}
	_, delegated := authz.DelegatedVia(sub)
	return delegated
}

func (h *handlers) refusePickOffAnAria(id string) error {
	if n, ok := h.angelus.Backend.NodeLink(id); !ok || n.Kind != store.KindConversation {
		return fmt.Errorf("models pick: %s is not an aria, and a model is picked only for an aria", id)
	}
	return nil
}

func (h *handlers) refuseDelegatedPickBeyondAllowance(ctx context.Context, id, prov string) error {
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return err
	}
	via, delegated := authz.DelegatedVia(sub)
	if !delegated || authz.ActsForOwner(h.angelus.owner(), sub) {
		return nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return err
	}
	box := snap.Lookup("system.sandbox")
	if box != nil && h.boxListsProvider(*box, prov) {
		return nil
	}
	where := "is in no box"
	if box != nil {
		where = fmt.Sprintf("is in box %s, whose providers (sandbox.boxes.%s.providers) do not list it", *box, *box)
	}
	return fmt.Errorf("models pick: %s acts for %s, who is not the owner, so it may pick only a provider the aria's box lists, and %s %s", via, sub.Principal, id, where)
}

func (h *handlers) boxListsProvider(name, prov string) bool {
	loaded, _ := h.settings()
	if loaded == nil {
		return false
	}
	b, ok := loaded.Box(name)
	return ok && (b.AnyProvider() || slices.Contains(b.Providers, prov))
}
