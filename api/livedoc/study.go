package livedoc

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

func FoldStudy(deltas map[string]FormDelta, fid string, kind FormKind, keys []string, p form.Patch) {
	for _, ent := range p.Entries() {
		k, v := ent.Key, ent.New
		if ent.IsRemoval() {
			continue
		}
		if k == form.KeyLibrettoAlive {
			if strings.TrimSpace(string(v)) == "false" {
				d := FormDelta{Kind: kind, Event: FormDeleted, Form: fid}
				if to, ok := p.Entry(form.KeyMovedTo); ok && !to.IsRemoval() {
					d.Value = to.New
				}
				deltas[fid] = d
			}
			continue
		}
		if k == form.KeyMovedTo || !form.StudyKeyShown(k, keys) {
			continue
		}
		putStudy(deltas, fid+"."+k, FormDelta{Value: v, Prev: ent.Old, Kind: kind, Event: FormSet, Form: fid})
	}
	for _, ent := range p.Entries() {
		if !ent.IsRemoval() {
			continue
		}
		k := ent.Key
		if k == form.KeyLibrettoAlive || !form.StudyKeyShown(k, keys) {
			continue
		}
		putStudy(deltas, fid+"."+k, FormDelta{Prev: ent.Old, Kind: kind, Event: FormRemoved, Form: fid})
	}
}

func putStudy(deltas map[string]FormDelta, key string, d FormDelta) {
	if prior, ok := deltas[key]; ok {
		d.Prev = prior.Prev
	}
	deltas[key] = d
}

func BoundStudyDeltas(deltas map[string]FormDelta, limits form.DeltaLimits) map[string]FormDelta {
	if limits.TotalBytes <= 0 || len(deltas) == 0 {
		return deltas
	}
	byForm := map[string][]string{}
	for k, d := range deltas {
		if d.Event != FormDeleted && d.Event != FormElided {
			byForm[d.Form] = append(byForm[d.Form], k)
		}
	}
	for fid, keys := range byForm {
		slices.Sort(keys)
		spent, cut := 0, 0
		var kind FormKind
		for _, k := range keys {
			d := deltas[k]
			kind = d.Kind
			size := len(k) + len(d.Value) + len(d.Prev)
			if spent > 0 && spent+size > limits.TotalBytes {
				delete(deltas, k)
				cut++
				continue
			}
			spent += size
		}
		if cut > 0 {
			hint, _ := json.Marshal(form.ElisionHint(fid, cut))
			deltas[fid+studyElidedSuffix] = FormDelta{Value: hint, Kind: kind, Event: FormElided, Form: fid, Count: cut}
		}
	}
	return deltas
}

const studyElidedSuffix = ".…"
