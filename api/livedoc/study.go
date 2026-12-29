package livedoc

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

func FoldStudy(deltas map[string]FormDelta, fid string, kind FormKind, keys []string, ps ...form.Patch) {
	f := studyFold{deltas: deltas, fid: fid, kind: kind, keys: keys, below: map[string][]string{}}
	for path, d := range deltas {
		if key, ok := strings.CutPrefix(path, fid+"."); ok && !d.Superseded {
			f.tellAncestors(key)
		}
	}
	for _, p := range ps {
		f.fold(p)
	}
}

const resyncSuffix = ".⟳"

func ResyncPath(fid string) string { return fid + resyncSuffix }

type studyFold struct {
	deltas map[string]FormDelta
	fid    string
	kind   FormKind
	keys   []string
	below  map[string][]string
}

func (f *studyFold) fold(p form.Patch) {
	entries := p.Entries()
	for _, ent := range entries {
		if form.StudyKeyShown(ent.Key, f.keys) {
			f.supersedeBelow(ent.Key)
		}
	}
	for _, ent := range entries {
		k, v := ent.Key, ent.New
		if ent.IsRemoval() {
			continue
		}
		if k == form.KeyLibrettoAlive {
			if strings.TrimSpace(string(v)) == "false" {
				d := FormDelta{Kind: f.kind, Event: FormDeleted, Form: f.fid}
				if to, ok := p.Entry(form.KeyMovedTo); ok && !to.IsRemoval() {
					d.Value = to.New
				}
				f.deltas[f.fid] = d
			}
			continue
		}
		if k == form.KeyMovedTo || !form.StudyKeyShown(k, f.keys) {
			continue
		}
		f.put(k, FormDelta{Value: v, Prev: ent.Old, Kind: f.kind, Event: FormSet, Form: f.fid})
	}
	for _, ent := range entries {
		if !ent.IsRemoval() {
			continue
		}
		k := ent.Key
		if k == form.KeyLibrettoAlive || !form.StudyKeyShown(k, f.keys) {
			continue
		}
		f.put(k, FormDelta{Prev: ent.Old, Kind: f.kind, Event: FormRemoved, Form: f.fid})
	}
}

func (f *studyFold) supersedeBelow(key string) {
	for _, lower := range f.below[key] {
		path := f.fid + "." + lower
		d := f.deltas[path]
		d.Superseded = true
		f.deltas[path] = d
	}
	delete(f.below, key)
}

func (f *studyFold) tellAncestors(key string) {
	for i := strings.LastIndexByte(key, '.'); i > 0; i = strings.LastIndexByte(key[:i], '.') {
		f.below[key[:i]] = append(f.below[key[:i]], key)
	}
}

func (f *studyFold) put(key string, d FormDelta) {
	path := f.fid + "." + key
	prior, told := f.deltas[path]
	if told {
		d.Prev = prior.Prev
	}
	f.deltas[path] = d
	if !told || prior.Superseded {
		f.tellAncestors(key)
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
