package angelus

import (
	"encoding/json"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) withForkIdle(dress, policy form.Patch, inherited form.Snapshot) form.Patch {
	idle := h.config.ForkIdle()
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
