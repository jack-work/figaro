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

type studyStampsRead struct {
	seen  []sourceAt
	first map[string]uint64
}

type sourceAt struct {
	source string
	at     uint64
}

func (b *XwalBackend) readStudyStamps(id string) studyStampsRead {
	read := studyStampsRead{first: map[string]uint64{}}
	if err := b.refuseUnreadableChannel(id, chanIR); err != nil {
		return read
	}
	seen := map[string]bool{}
	for _, e := range b.studyStamps(id) {
		for source, v := range e.StudyVersions {
			if !seen[source] {
				seen[source] = true
				read.seen = append(read.seen, sourceAt{source, v})
			}
			if _, ok := read.first[source]; !ok && v > 0 {
				read.first[source] = v
			}
		}
	}
	return read
}

func (b *XwalBackend) studyStampsIn(reads map[string]studyStampsRead, id string) studyStampsRead {
	read, ok := reads[id]
	if !ok {
		read = b.readStudyStamps(id)
		reads[id] = read
	}
	return read
}
