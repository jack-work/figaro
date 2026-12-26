package livedoc

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

func FoldStudy(deltas map[string]FormDelta, fid string, kind FormKind, keys []string, p form.Patch) {
	supersede(deltas, fid, keys, p)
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

func supersede(deltas map[string]FormDelta, fid string, keys []string, p form.Patch) {
	if len(deltas) == 0 {
		return
	}
	touched := map[string]bool{}
	for _, ent := range p.Entries() {
		if form.StudyKeyShown(ent.Key, keys) {
			touched[ent.Key] = true
		}
	}
	for path, d := range deltas {
		key, ok := strings.CutPrefix(path, fid+".")
		if ok && !d.Superseded && UnderAny(key, touched) {
			d.Superseded = true
			deltas[path] = d
		}
	}
}

func UnderAny(key string, paths map[string]bool) bool {
	for i := strings.LastIndexByte(key, '.'); i > 0; i = strings.LastIndexByte(key[:i], '.') {
		if paths[key[:i]] {
			return true
		}
	}
	return false
}

func ParentsFirst(deltas map[string]FormDelta, fid string) []string {
	var paths []string
	for path, d := range deltas {
		if d.Form == fid {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func putStudy(deltas map[string]FormDelta, key string, d FormDelta) {
	if prior, ok := deltas[key]; ok {
		d.Prev = prior.Prev
	}
	deltas[key] = d
}

func BoundStudyDeltas(deltas map[string]FormDelta, limits form.DeltaLimits) map[string]FormDelta {
	forms := map[string]bool{}
	for _, d := range deltas {
		forms[d.Form] = true
	}
	for fid := range forms {
		BoundStudyForm(deltas, fid, limits.TotalBytes)
	}
	return deltas
}

func BoundStudyForm(deltas map[string]FormDelta, fid string, limit int) {
	if limit <= 0 {
		return
	}
	spent := 0
	var cut []string
	var kind FormKind
	for _, k := range ParentsFirst(deltas, fid) {
		d := deltas[k]
		if d.Event == FormDeleted || d.Event == FormElided || d.Event == FormResync {
			continue
		}
		kind = d.Kind
		size := len(k) + len(d.Value) + len(d.Prev)
		if spent > 0 && spent+size > limit {
			delete(deltas, k)
			cut = append(cut, strings.TrimPrefix(k, fid+"."))
			continue
		}
		spent += size
	}
	if len(cut) > 0 {
		deltas[fid+ElidedSuffix] = Elided(fid, kind, cut)
	}
}

func Elided(fid string, kind FormKind, cut []string) FormDelta {
	hint, _ := json.Marshal(form.ElisionHint(fid, len(cut)))
	return FormDelta{Value: hint, Kind: kind, Event: FormElided, Form: fid, Count: len(cut), Cut: cut}
}

const ElidedSuffix = ".…"
