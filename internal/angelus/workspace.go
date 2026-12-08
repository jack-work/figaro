package angelus

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/figaro"
)

func (h *handlers) dropHostCwdInBox(id string, dressedCwd bool) error {
	if dressedCwd {
		return nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return err
	}
	kind := ""
	if v := snap.Lookup("system.sandbox"); v != nil {
		kind = *v
	}
	loaded, _ := h.settings()
	if _, boxed := loaded.Box(kind); !boxed {
		return nil
	}
	if v := snap.Lookup("system.cwd"); v == nil || *v == "" {
		return nil
	}
	_, err = h.angelus.Backend.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, nil, []string{"system.cwd"}))
	return err
}

func (h *handlers) killSessions(id string) int {
	n := 0
	if h.angelus.Sessions != nil {
		n, _ = h.angelus.Sessions.KillScope(id)
	}
	if h.angelus.Backend == nil {
		return n
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		slog.Warn("sessions in a box may outlive the aria: its box cannot be read", "id", id, "err", err)
		return n
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cleared []string
	for _, box := range boxesOf(snap) {
		m, err := h.reapBox(ctx, id, box)
		if err != nil {
			slog.Warn("sessions in the box may outlive the aria", "id", id, "box", box, "err", err)
			continue
		}
		n += m
		if snap.Has(form.SandboxUnreapedOf(box)) {
			cleared = append(cleared, form.SandboxUnreapedOf(box))
		}
	}
	if len(cleared) > 0 {
		if _, err := h.angelus.Backend.ApplyFormPrivileged(id, form.Build(snap, nil, cleared)); err != nil {
			slog.Warn("kill ended the sessions in boxes the aria had left, but could not clear them from its form", "id", id, "err", err)
		}
	}
	return n
}

func boxesOf(snap form.Snapshot) []string {
	seen := map[string]bool{"local": true}
	var out []string
	boxes := []string{figaro.SandboxOf(snap)}
	if bound := snap.Lookup(form.SandboxBoundKey); bound != nil {
		boxes = append(boxes, *bound)
	}
	for _, box := range append(boxes, form.UnreapedBoxes(snap)...) {
		if !seen[box] {
			seen[box] = true
			out = append(out, box)
		}
	}
	return out
}

func (h *handlers) refuseUnreadableBoxes(ids []string) error {
	for _, id := range ids {
		if _, err := h.boxOf(id); err != nil {
			return fmt.Errorf("the box of %s cannot be read, so its sessions could not go with it: %w", id, err)
		}
	}
	return nil
}

func (h *handlers) sandboxOf(id string) string {
	box, _ := h.boxOf(id)
	return box
}

func (h *handlers) boxOf(id string) (string, error) {
	if h.angelus.Backend == nil {
		return "", nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return "", err
	}
	if v := snap.Lookup("system.sandbox"); v != nil {
		return *v, nil
	}
	return "", nil
}
