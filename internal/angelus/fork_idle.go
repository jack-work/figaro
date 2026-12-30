package angelus

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) withForkIdle(idle time.Duration, dress, policy form.Patch, inherited form.Snapshot) form.Patch {
	if idle <= 0 {
		return dress
	}
	for _, key := range lifetimeSpanKeys {
		for _, patch := range []form.Patch{dress, policy} {
			if _, stated := patch.Entry(key); stated {
				return dress
			}
		}
	}
	set := map[string]json.RawMessage{}
	for _, key := range []string{store.SystemTTLKey, store.SystemKeepaliveKey} {
		if held, ok := h.lifetimeOf(key, inherited); ok && held >= 0 && held < idle {
			continue
		}
		set[key], _ = json.Marshal(idle.String())
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, set, nil))
}

func (h *handlers) forkIdleOf(byAPerson bool) time.Duration {
	if byAPerson {
		return h.config.OwnForkIdle()
	}
	return h.config.ForkIdle()
}

func (h *handlers) bornWithForkIdle(keepalive string) bool {
	return slices.Contains([]string{h.config.ForkIdle().String(), h.config.OwnForkIdle().String()}, keepalive)
}
