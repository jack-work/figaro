package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/jkauthz"
)

func (h *handlers) childrenBoxOf(ctx context.Context, begetters ...string) (string, error) {
	loaded, _ := h.settings()
	if !loaded.AnyBoxHasChildren() {
		return "", nil
	}
	var boxes []string
	if sub, err := authz.SubjectOf(ctx); err == nil {
		if home, ok := homeSandbox(sub.Principal); ok {
			boxes = append(boxes, home)
		}
	}
	for _, id := range append(begetters, authz.FigaroOf(ctx)) {
		if id == "" {
			continue
		}
		snap, err := h.angelus.Backend.FormState(id)
		if err != nil {
			return "", fmt.Errorf("the box %s's children are born in cannot be read: %w", id, err)
		}
		box := loaded.DefaultSandbox()
		if s := snap.Lookup("system.sandbox"); s != nil && *s != "" {
			box = *s
		}
		boxes = append(boxes, box)
	}
	for _, b := range boxes {
		if c := loaded.ChildrenBox(b); c != "" {
			return c, nil
		}
	}
	return "", nil
}

func (h *handlers) heirBoxOf(ctx context.Context, outfits []string, begetters ...string) (string, error) {
	children, err := h.childrenBoxOf(ctx, begetters...)
	if children == "" || err != nil {
		return "", err
	}
	if box := h.sandboxDressedBy(ctx, outfits); box != "" {
		return box, nil
	}
	return children, nil
}

func (h *handlers) sandboxDressedBy(ctx context.Context, outfits []string) string {
	var setting []string
	box := ""
	for _, o := range outfits {
		dressed, err := h.dress([]string{o}, nil)
		if err != nil {
			return ""
		}
		if s := (form.Snapshot{}).Apply(dressed).Lookup("system.sandbox"); s != nil && *s != "" {
			setting, box = append(setting, o), *s
		}
	}
	if box == "" || h.refuseBoxOutfits(ctx, setting, true) != nil || h.refuseOutfitGrants(ctx, setting) != nil {
		return ""
	}
	if h.holdsUseOn(ctx, box) != nil {
		return ""
	}
	return box
}

func asFigaroInBox(box, id string) context.Context {
	ctx := authz.WithSubject(context.Background(), jkauthz.Subject{Principal: authz.BoxPrincipal(box)})
	return authz.WithToolOf(authz.WithEndpoint(ctx, authz.EndpointBox), id)
}

func (h *handlers) holdsUseOn(ctx context.Context, box string) error {
	raw, _ := json.Marshal(box)
	pin, err := h.grantSandbox(ctx, form.Snapshot{}.Apply(form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": raw}, nil)))
	if err != nil {
		return err
	}
	if !pin.IsIdentity() {
		return fmt.Errorf("sandbox %q: a birth is pinned there, and the caller holds no use on it", box)
	}
	return nil
}

func (h *handlers) pinSandbox(id, box string) error {
	raw, _ := json.Marshal(box)
	_, err := h.angelus.Backend.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": raw}, nil))
	return err
}

func (h *handlers) successorBox(old string, snap form.Snapshot, outfit string) (string, error) {
	loaded, _ := h.settings()
	box := loaded.DefaultSandbox()
	if s := snap.Lookup("system.sandbox"); s != nil && *s != "" {
		box = *s
	}
	if box == "" || loaded.ChildrenBox(box) == "" {
		return "", nil
	}
	var outfits []string
	if outfit != "" {
		outfits = strings.Split(outfit, ",")
	}
	ctx := asFigaroInBox(box, old)
	heir, err := h.heirBoxOf(ctx, outfits, old)
	if heir == "" || err != nil {
		return "", err
	}
	if err := h.holdsUseOn(ctx, heir); err != nil {
		return "", fmt.Errorf("the successor of %s, in box %s: %w", old, box, err)
	}
	return heir, nil
}
