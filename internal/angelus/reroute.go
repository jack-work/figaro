package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jack-work/jkauthz"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func (h *handlers) reroute(ctx context.Context, params json.RawMessage) (any, error) {
	var req rpc.RerouteRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if req.FigaroID == "" || len(req.Outfits) == 0 {
		return nil, fmt.Errorf("reroute: a figaro and outfit names are required")
	}
	id, err := h.canonicalID(ctx, req.FigaroID)
	if err != nil {
		return nil, fmt.Errorf("reroute: %w", err)
	}
	if err := h.allowed(ctx, rpc.VerbSet, authz.Aria(id)); err != nil {
		return nil, err
	}
	if err := h.refuseRerouteBy(ctx, id); err != nil {
		return nil, err
	}
	patch, err := h.dressRoute(req.Outfits, req.Pins)
	if err != nil {
		return nil, err
	}
	setParams, err := json.Marshal(rpc.SetRequest{Patch: patch})
	if err != nil {
		return nil, err
	}
	if setParams, err = rpc.WithAria(setParams, id); err != nil {
		return nil, err
	}
	owner := authz.WithSubject(inProcess(context.Background()), jkauthz.Subject{Principal: h.angelus.owner()})
	return h.ariaMethod(rpc.MethodSet)(authz.WithWriter(owner, authz.FigaroOf(ctx)), setParams)
}

func (h *handlers) refuseRerouteBy(ctx context.Context, id string) error {
	if _, boxed := callerBox(ctx); boxed {
		return fmt.Errorf("reroute: a box never moves a route: it is owner-held")
	}
	if authz.FigaroOf(ctx) == "" {
		if h.callerIsOwner(ctx) {
			return nil
		}
		return fmt.Errorf("reroute: only the owner, or a figaro holding whole set on %s, moves its route", id)
	}
	if err := h.figaroGrant(ctx, rpc.VerbSet, authz.Aria(id), func(v authz.FigaroView, s jkauthz.Subject) bool {
		return v.AllowWhole(s, rpc.VerbSet, authz.Aria(id))
	}, "holds only keyed set there, and a reroute writes the owner-held route"); err != nil {
		return err
	}
	if slices.Contains(h.ancestorsOf(lineage{of: id, self: true}), authz.FigaroOf(ctx)) {
		return nil
	}
	return h.figaroGrant(ctx, rpc.VerbSet, authz.Aria(id), func(v authz.FigaroView, _ jkauthz.Subject) bool {
		return v.Written()
	}, "is neither the figaro itself nor its ancestor, and no written set grant reaches it, so it may not move its route")
}

func (h *handlers) dressRoute(outfits []string, pins *rpc.FormPatch) (form.Patch, error) {
	folded, err := h.dress(outfits, nil)
	if err != nil {
		return form.Patch{}, err
	}
	set, drops := routeOf(form.Snapshot{}.Apply(folded))
	if _, ok := set["system.provider"]; !ok {
		return form.Patch{}, fmt.Errorf("reroute: outfit %s names no system.provider", strings.Join(outfits, ","))
	}
	if pins == nil {
		return form.Build(form.Snapshot{}, set, drops), nil
	}
	pinned, unpinned, err := routeLeaves(*pins)
	if err != nil {
		return form.Patch{}, err
	}
	under := ""
	_ = json.Unmarshal(set["system.provider"], &under)
	for k, v := range pinned {
		set[k] = v
	}
	for _, k := range unpinned {
		delete(set, k)
	}
	if seat, alone := seatProviderAlone(pinned); alone {
		drop, err := orphanedModel(seat, under)
		if err != nil {
			return form.Patch{}, fmt.Errorf("reroute: %w", err)
		}
		if drop {
			delete(set, "system.model")
		}
	}
	return form.Build(form.Snapshot{}, set, unsetRouteKeys(set)), nil
}

func unsetRouteKeys(set map[string]json.RawMessage) []string {
	var out []string
	for _, k := range form.RouteKeys {
		if _, ok := set[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

func routeLeaves(pins form.Patch) (map[string]json.RawMessage, []string, error) {
	set := map[string]json.RawMessage{}
	var drops []string
	var walk func(form.Patch, string) error
	walk = func(q form.Patch, at string) error {
		switch {
		case q.Scalar != nil:
			return pinLeaf(set, at, q.Scalar.After)
		case q.List != nil:
			return fmt.Errorf("reroute: a pin at %s is a list; pins are route key leaves (%s)", pinPath(at), strings.Join(form.RouteKeys, ", "))
		case q.Object != nil:
			for k, v := range q.Object.Set {
				path, err := joinPin(at, k)
				if err != nil {
					return err
				}
				if err := pinLeaf(set, path, v); err != nil {
					return err
				}
			}
			for k := range q.Object.Delete {
				path, err := joinPin(at, k)
				if err != nil {
					return err
				}
				if err := refuseUnroutedPin(path); err != nil {
					return err
				}
				drops = append(drops, path)
			}
			for k, c := range q.Object.Update {
				path, err := joinPin(at, k)
				if err != nil {
					return err
				}
				if err := walk(c, path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(pins, ""); err != nil {
		return nil, nil, err
	}
	for _, k := range drops {
		delete(set, k)
	}
	return set, drops, nil
}

func pinLeaf(set map[string]json.RawMessage, path string, v form.Value) error {
	if err := refuseUnroutedPin(path); err != nil {
		return err
	}
	raw := bytes.TrimSpace(v.Raw())
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
		return fmt.Errorf("reroute: the pin at %s is %s; a route key holds a scalar", path, map[byte]string{'{': "an object", '[': "a list"}[raw[0]])
	}
	set[path] = v.Raw()
	return nil
}

func refuseUnroutedPin(path string) error {
	if slices.Contains(form.RouteKeys, path) {
		return nil
	}
	return fmt.Errorf("reroute: %s is not a route key; a pin sets or removes one of %s whole", pinPath(path), strings.Join(form.RouteKeys, ", "))
}

func joinPin(at, k string) (string, error) {
	if k == "" {
		return "", fmt.Errorf("reroute: a pin under %s has an empty member name", pinPath(at))
	}
	if at == "" {
		return k, nil
	}
	return at + "." + k, nil
}

func pinPath(path string) string {
	if path == "" {
		return "the whole form"
	}
	return path
}
