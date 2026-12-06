package store

import (
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

const StudiesKey = form.StudiesKey

func studiesOf(snap interface {
	Get(string) (json.RawMessage, bool)
}) []string {
	raw, ok := form.RuntimeGet(snap, StudiesKey)
	if !ok {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil
	}
	return ids
}

const legacyLibrettoPrefix = "@libretto::"

func legacyLibrettoSource(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, legacyLibrettoPrefix)
	return rest, ok && rest != ""
}

func isReservedStump(id string) bool {
	if id == topologyStump || isReservedForm(id) {
		return true
	}
	_, legacy := legacyLibrettoSource(id)
	return legacy
}

func (b *XwalBackend) studiersBySource() map[string][]string {
	want := map[string][]string{}
	for _, n := range b.store.Nodes() {
		if n.ID == rootID || isReservedStump(n.ID) {
			continue
		}
		snap, err := b.FormState(n.ID)
		if err != nil {
			continue
		}
		for _, formID := range studiesOf(snap) {
			src := strings.TrimPrefix(formID, "@")
			want[src] = append(want[src], n.ID)
		}
	}
	return want
}
