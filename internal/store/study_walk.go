package store

import (
	"encoding/json"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type StudyWalk struct {
	b    *XwalBackend
	aria string
	log  arialog.Log[[]json.RawMessage]

	start  uint64
	next   uint64
	ahead  *arialog.Entry[[]json.RawMessage]
	opened bool

	lastRow  uint64
	stampsAt map[string]uint64
	stamped  bool
	unread   []uint64

	waits map[string][]waitingRow
	freed map[string]uint64
	told  map[string]toldAt
}

type waitingRow struct {
	lt  uint64
	row StudyRow
}

type toldAt struct {
	lt      uint64
	version uint64
	stood   bool
}

func (b *XwalBackend) WalkStudyRows(ariaID string, after uint64) *StudyWalk {
	return &StudyWalk{b: b, aria: ariaID, start: after,
		waits: map[string][]waitingRow{}, freed: map[string]uint64{}, told: map[string]toldAt{}}
}

func (w *StudyWalk) open() bool {
	if w.opened {
		return true
	}
	if w.log == nil {
		log, err := w.b.OpenStudyDeltas(w.aria)
		if err != nil {
			return false
		}
		w.log = log
	}
	w.next = 1
	if w.start > 0 {
		if tail, ok := rowTail(w.log); ok {
			w.next = firstStudyRowPast(w.log, tail, w.start)
		}
	}
	w.opened = true
	return true
}

func (w *StudyWalk) See(e arialog.Entry[message.Message]) {
	if !w.open() {
		return
	}
	for {
		if w.ahead == nil {
			page, _ := w.log.ReadPage(w.next, 0, 1)
			if len(page) == 0 {
				return
			}
			w.ahead, w.next = &page[0], page[0].LT+1
		}
		if w.ahead.FigaroLT > e.LT {
			return
		}
		w.take(*w.ahead, e)
		w.ahead = nil
	}
}

func (w *StudyWalk) take(r arialog.Entry[[]json.RawMessage], at arialog.Entry[message.Message]) {
	w.lastRow, w.stampsAt, w.stamped = r.FigaroLT, nil, false
	if r.FigaroLT == at.LT {
		w.stampsAt, w.stamped = at.StudyVersions, true
	}
	if len(r.Payload) != 1 {
		return
	}
	row, err := DecodeStudyRow(r.Payload[0])
	if err != nil {
		w.unread = append(w.unread, r.FigaroLT)
		return
	}
	for fid, own := range row.byForm() {
		if r.FigaroLT > w.freed[fid] {
			w.waits[fid] = append(w.waits[fid], waitingRow{lt: r.FigaroLT, row: own})
		}
	}
}

func (r StudyRow) byForm() map[string]StudyRow {
	out := map[string]StudyRow{}
	for path, d := range r.Deltas {
		own, ok := out[d.Form]
		if !ok {
			own = StudyRow{Deltas: map[string]livedoc.FormDelta{}, Windows: map[string]StudyWindowTold{}}
			if told, ok := r.Windows[d.Form]; ok {
				own.Windows[d.Form] = told
			}
			out[d.Form] = own
		}
		own.Deltas[path] = d
	}
	return out
}

func (w *StudyWalk) Window(fid string, after uint64, upTo arialog.Entry[message.Message]) (ps []message.Patch, changes int, resync, ok bool) {
	if !w.open() {
		return nil, 0, false, false
	}
	if after < w.start || after < w.freed[fid] {
		return w.b.StudyWindow(w.aria, after, upTo.LT, fid)
	}
	for _, lt := range w.unread {
		if lt > after && lt <= upTo.LT {
			return nil, 0, false, false
		}
	}
	if max(w.lastRow, after) != upTo.LT && !w.stoodStill(fid, after, upTo) {
		return nil, 0, false, false
	}
	f := studyFold{fresh: after == 0}
	for _, r := range w.waits[fid] {
		if r.lt > after && r.lt <= upTo.LT {
			f.row(r.row, fid)
		}
	}
	return f.patches(), f.count.Changes, f.resync, true
}

func (w *StudyWalk) stoodStill(fid string, after uint64, upTo arialog.Entry[message.Message]) bool {
	now := upTo.StudyVersions[fid]
	if w.lastRow > after {
		if w.stamped {
			at, stood := w.stampsAt[fid]
			return stood && at == now
		}
		return w.b.studyStoodStill(w.aria, w.lastRow, upTo.LT, fid)
	}
	if t, known := w.told[fid]; known && t.lt == after {
		return after > 0 && t.stood && t.version == now
	}
	return w.b.studyStoodStill(w.aria, after, upTo.LT, fid)
}

func (w *StudyWalk) Told(e arialog.Entry[message.Message], held func(fid string) bool) {
	for fid, v := range e.StudyVersions {
		if !held(fid) {
			w.free(fid, e.LT, toldAt{lt: e.LT, version: v, stood: true})
		}
	}
	if len(e.StudyVersions) > 0 {
		for fid := range w.waits {
			if _, asked := e.StudyVersions[fid]; !asked {
				w.drop(fid, e.LT)
			}
		}
	}
}

func (w *StudyWalk) End(fid string, e arialog.Entry[message.Message]) {
	v, stood := e.StudyVersions[fid]
	w.free(fid, e.LT, toldAt{lt: e.LT, version: v, stood: stood})
}

func (w *StudyWalk) free(fid string, lt uint64, t toldAt) {
	w.told[fid] = t
	w.drop(fid, lt)
}

func (w *StudyWalk) drop(fid string, lt uint64) {
	kept := w.waits[fid][:0]
	for _, r := range w.waits[fid] {
		if r.lt > lt {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		delete(w.waits, fid)
	} else {
		w.waits[fid] = kept
	}
	w.freed[fid] = max(w.freed[fid], lt)
}

func firstStudyRowPast(log arialog.Log[[]json.RawMessage], tail arialog.Entry[[]json.RawMessage], after uint64) uint64 {
	if tail.FigaroLT <= after {
		return tail.LT + 1
	}
	lo, hi := uint64(1), tail.LT
	for lo < hi {
		mid := lo + (hi-lo)/2
		if at, ok := rowCoords(log, mid); !ok || at.FigaroLT > after {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}
