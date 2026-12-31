package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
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
	if !loaded.KeepsItsOwnPaths(kind) {
		return nil
	}
	if v := snap.Lookup("system.cwd"); v == nil || *v == "" {
		return nil
	}
	_, err = h.angelus.Backend.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, nil, []string{"system.cwd"}))
	return err
}

func (h *handlers) killSessions(id string) int {
	n, hostContained := 0, true
	if h.angelus.Sessions != nil {
		n, hostContained = h.angelus.Sessions.KillScope(id)
	}
	if h.angelus.Backend == nil {
		return n
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		slog.Warn("sessions in a box may outlive the aria: its box cannot be read", "id", id, "err", err)
		return n
	}
	ended := []boxEnd{{box: "local", contained: hostContained}}
	boxes := boxesOf(snap)
	if _, boxed := h.localBox(); boxed {
		ended, boxes = nil, append(boxes, config.LocalSandbox)
	}
	ends := make([]boxEnd, len(boxes))
	var wg sync.WaitGroup
	for i, box := range boxes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), boxReapTimeout)
			defer cancel()
			ends[i].box = box
			ends[i].killed, ends[i].contained, ends[i].err = h.reapBox(ctx, id, box)
		}()
	}
	wg.Wait()
	set, drop := map[string]json.RawMessage{}, []string(nil)
	now := time.Now()
	for _, e := range append(ended, ends...) {
		key := form.SandboxUnreapedOf(e.box)
		switch {
		case e.err != nil:
			slog.Warn("sessions in the box may outlive the aria", "id", id, "box", e.box, "err", e.err)
		case !e.contained:
			slog.Warn("kill ended the aria's sessions, but the box has no cgroup: processes that left their group may still run there", "id", id, "box", e.box)
			set[key], _ = json.Marshal(figaro.UnconfirmedMarker(e.box, id, now))
		case snap.Has(key):
			if marked, _ := snap.Get(key); !figaro.Unconfirmed(marked) {
				drop = append(drop, key)
			}
		}
		n += e.killed
	}
	if len(set) > 0 || len(drop) > 0 {
		if _, err := h.angelus.Backend.ApplyFormPrivileged(id, form.Build(snap, set, drop)); err != nil {
			slog.Warn("kill could not record on the aria's form what it ended in each box", "id", id, "err", err)
		}
	}
	return n
}

func (h *handlers) localBox() (config.BoxConfig, bool) {
	loaded, _ := h.settings()
	return loaded.LocalBox()
}

const boxReapTimeout = 10 * time.Second

type boxEnd struct {
	box       string
	killed    int
	contained bool
	err       error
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

func (h *handlers) withoutUnboundForms(ids []string) []string {
	if h.angelus.Backend == nil {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		n, ok := h.angelus.Backend.NodeLink(id)
		return ok && n.Kind == store.KindForm
	})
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
