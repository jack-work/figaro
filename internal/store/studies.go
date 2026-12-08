package store

import (
	"encoding/json"
	"github.com/jack-work/figaro/internal/progress"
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

func (b *XwalBackend) studiersBySource() (want map[string][]string, unreadable []string) {
	if hook := b.scanningDeclarations; hook != nil {
		hook()
	}
	want = map[string][]string{}
	for _, n := range b.store.Nodes() {
		if n.ID == rootID || isReservedStump(n.ID) || b.Buried(n.ID) {
			continue
		}
		progress.Bump(1)
		snap, err := b.peekFormState(n.ID)
		if err != nil {
			if !FormGone(err) {
				unreadable = append(unreadable, n.ID)
			}
			continue
		}
		for _, formID := range studiesOf(snap) {
			src := strings.TrimPrefix(formID, "@")
			want[src] = append(want[src], n.ID)
		}
	}
	if hook := b.declarationsScanned; hook != nil {
		hook()
	}
	return want, unreadable
}

func (b *XwalBackend) peekFormState(id string) (form.Snapshot, error) {
	if isReservedForm(id) || b.IsHusk(id) {
		return b.FormState(id)
	}
	b.mu.Lock()
	f := b.forms[id]
	b.mu.Unlock()
	if f != nil {
		return f.Read().Snapshot, nil
	}
	if b.closed.Load() {
		return form.Snapshot{}, ErrClosed
	}
	if err := b.refuseUnreadableChannel(id, chanForm); err != nil {
		return form.Snapshot{}, err
	}
	opened, err := OpenForm(&xwalFormLog{backend: b, ariaID: id})
	if err != nil {
		return form.Snapshot{}, err
	}
	defer opened.Close()
	return opened.Read().Snapshot, nil
}
