package store

import (
	"encoding/json"
	"slices"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
)

func (b *XwalBackend) withForkRoute(parent string, atMainLT uint64, patch message.Patch) message.Patch {
	return withOwnRoute(b.formAtTheCut(parent, atMainLT), patch)
}

func withOwnRoute(base form.Snapshot, patch message.Patch) message.Patch {
	born := base.Apply(patch)
	want := models.Route(models.Subject(born))
	var have []string
	if raw, ok := born.Get(form.RouteKey); ok && json.Unmarshal(raw, &have) != nil {
		have = nil
	}
	if slices.Equal(want, have) {
		return patch
	}
	if want == nil {
		return form.Merge(patch, form.Build(born, nil, []string{form.RouteKey}))
	}
	raw, err := json.Marshal(want)
	if err != nil {
		return patch
	}
	return form.Merge(patch, form.Build(born, map[string]json.RawMessage{form.RouteKey: raw}, nil))
}

func (b *XwalBackend) formAtTheCut(parent string, atMainLT uint64) form.Snapshot {
	if parent == "" {
		return form.Snapshot{}
	}
	head, _ := b.FormState(parent)
	if atMainLT == 0 || b.store.atOrPastMainTail(parent, atMainLT) {
		return head
	}
	cut, err := b.store.formIndexAt(parent, atMainLT)
	if err != nil {
		return head
	}
	at, err := b.FormStateAt(parent, cut)
	if err != nil {
		return head
	}
	return at
}
