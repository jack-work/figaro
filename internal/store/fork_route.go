package store

import (
	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
)

func (b *XwalBackend) withWhatTheCutHolds(parent string, atMainLT uint64, patch message.Patch) message.Patch {
	cut := b.formAtTheCut(parent, atMainLT)
	studies, _ := form.StudiesKeyed(cut)
	return models.StampRoute(cut, form.Merge(studies, patch))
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
