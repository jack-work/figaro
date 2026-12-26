package store

import (
	"encoding/json"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func (b *XwalBackend) StudyWindow(ariaID string, after, upTo uint64, fid string) (ps []message.Patch, changes int, resync, ok bool) {
	log, err := b.OpenStudyDeltas(ariaID)
	if err != nil {
		return nil, 0, false, false
	}
	rows := StudyRowsBetween(log, after, upTo)
	last := after
	if len(rows) > 0 {
		last = rows[len(rows)-1].FigaroLT
	}
	if last != upTo && !b.studyStoodStill(ariaID, last, upTo, fid) {
		return nil, 0, false, false
	}
	var w studyFold
	for _, e := range rows {
		if len(e.Payload) != 1 {
			continue
		}
		row, err := DecodeStudyRow(e.Payload[0])
		if err != nil {
			return nil, 0, false, false
		}
		w.row(row, fid)
	}
	return w.patches(), w.count.Changes, w.resync, true
}

func (b *XwalBackend) studyStoodStill(ariaID string, from, to uint64, fid string) bool {
	if from == 0 {
		return false
	}
	h, err := b.handle(ariaID)
	if err != nil {
		return false
	}
	then, ok := h.ir.Lookup(from)
	if !ok {
		return false
	}
	now, ok := h.ir.Lookup(to)
	if !ok {
		return false
	}
	at, stood := then.StudyVersions[fid]
	return stood && at == now.StudyVersions[fid]
}

const studyRowsPage = 256

func StudyRowsBetween(log arialog.Log[[]json.RawMessage], after, upTo uint64) []arialog.Entry[[]json.RawMessage] {
	tail, ok := log.PeekTail()
	if !ok || tail.FigaroLT <= after {
		return nil
	}
	lo, hi := uint64(1), tail.LT
	for lo < hi {
		mid := lo + (hi-lo)/2
		page, _ := log.ReadPage(mid, 0, 1)
		if len(page) == 0 || page[0].FigaroLT > after {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	var out []arialog.Entry[[]json.RawMessage]
	reach := 1
	for from := lo; from <= tail.LT; {
		page, _ := log.ReadPage(from, 0, reach)
		if len(page) == 0 {
			break
		}
		for _, e := range page {
			if e.FigaroLT > upTo {
				return out
			}
			out = append(out, e)
		}
		from = page[len(page)-1].LT + 1
		reach = min(2*reach, studyRowsPage)
	}
	return out
}
