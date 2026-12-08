package store

import (
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func (b *XwalBackend) StudyWindow(ariaID string, after, upTo uint64, fid string) (ps []message.Patch, elided int, resync, ok bool) {
	log, err := b.OpenStudyDeltas(ariaID)
	if err != nil {
		return nil, 0, false, false
	}
	rows := StudyRowsBetween(log, after, upTo)
	if len(rows) == 0 || rows[len(rows)-1].FigaroLT != upTo {
		return nil, 0, false, false
	}
	base := form.Snapshot{}
	set := map[string]json.RawMessage{}
	removed := map[string]bool{}
	for _, e := range rows {
		if e.FigaroLT <= after || e.FigaroLT > upTo || len(e.Payload) != 1 {
			continue
		}
		var ds map[string]livedoc.FormDelta
		if json.Unmarshal(e.Payload[0], &ds) != nil {
			return nil, 0, false, false
		}
		for path, d := range ds {
			if d.Form != fid {
				continue
			}
			switch d.Event {
			case livedoc.FormElided:
				elided += d.Count
			case livedoc.FormResync:
				resync = true
			case livedoc.FormDeleted:
				set[form.KeyLibrettoAlive] = json.RawMessage("false")
			default:
				key := strings.TrimPrefix(path, fid+".")
				if !base.Has(key) && d.Prev != nil {
					base = base.SetPath(key, d.Prev)
				}
				if d.Event == livedoc.FormRemoved {
					removed[key] = true
					delete(set, key)
				} else {
					set[key] = d.Value
					delete(removed, key)
				}
			}
		}
	}
	var drops []string
	for key := range removed {
		drops = append(drops, key)
	}
	p := form.Build(base, set, drops)
	if p.IsIdentity() {
		return nil, elided, resync, true
	}
	return []message.Patch{p}, elided, resync, true
}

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
	for from := lo; from <= tail.LT; {
		page, _ := log.ReadPage(from, 0, 256)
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
	}
	return out
}
