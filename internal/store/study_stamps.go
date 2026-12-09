package store

import (
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/progress"

	fwtree "github.com/jack-work/figaro/figwal/tree"
)

type studyStampsOnly struct{}

func (b *XwalBackend) studyStampLog(id string) *treeLog[studyStampsOnly] {
	open := func(node string) arialog.Log[studyStampsOnly] {
		return newXwalLog[studyStampsOnly](b.store, node, chanIR, true)
	}
	return newTreeLog[studyStampsOnly](open(id), id,
		NewIRCache[studyStampsOnly](nil, open, nil, irKey[studyStampsOnly]),
		nil, irKey[studyStampsOnly],
		func() []fwtree.Ref { return b.store.Lineage(id) }).
		withNodeOpener(open).seedingTail()
}

func (b *XwalBackend) studyStamps(id string) []arialog.Entry[studyStampsOnly] {
	rows := b.studyStampLog(id).Read()
	progress.Bump(int64(len(rows)))
	return rows
}

func (b *XwalBackend) firstStudyVersions(studier string) map[string]uint64 {
	first := map[string]uint64{}
	if err := b.refuseUnreadableChannel(studier, chanIR); err != nil {
		return first
	}
	for _, e := range b.studyStamps(studier) {
		for source, v := range e.StudyVersions {
			if _, ok := first[source]; !ok && v > 0 {
				first[source] = v
			}
		}
	}
	return first
}
