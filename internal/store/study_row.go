package store

import (
	"encoding/json"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
)

const studyCollapseFrom = 32

type StudyWindowTold struct {
	Changes int        `json:"changes"`
	Patches int        `json:"patches"`
	Limit   int        `json:"limit,omitempty"`
	Net     bool       `json:"net,omitempty"`
	Told    *StudyEnds `json:"told,omitempty"`
	net     *StudyEnds
}

type StudyEnds struct {
	Set     map[string]json.RawMessage `json:"set,omitempty"`
	Removed []string                   `json:"removed,omitempty"`
}

type StudyRow struct {
	Deltas  map[string]livedoc.FormDelta
	Windows map[string]StudyWindowTold
}

type studyRowEntry struct {
	livedoc.FormDelta
	Superseded bool             `json:"superseded,omitempty"`
	Window     *StudyWindowTold `json:"window,omitempty"`
}

func CountStudyChanges(ps []VersionedPatch, keys []string, stateBefore func() (form.Snapshot, error)) StudyWindowTold {
	return countChanges(func(yield func(message.Patch) bool) {
		for _, vp := range ps {
			if !yield(vp.Patch) {
				return
			}
		}
	}, keys, func() (message.Patch, error) {
		before, err := stateBefore()
		if err != nil {
			return message.Patch{}, err
		}
		after := before
		for _, vp := range ps {
			after = after.Apply(vp.Patch)
		}
		return after.Diff(before), nil
	})
}

func countChanges(ps iter.Seq[message.Patch], keys []string, netOf func() (message.Patch, error)) StudyWindowTold {
	var w StudyWindowTold
	var net message.Patch
	var first []message.Patch
	together, netBytes, weighs := 0, 0, true
	for p := range ps {
		if p.IsIdentity() {
			continue
		}
		w.Patches++
		if len(keys) == 0 || form.TouchesStudyKeys(withoutOlderValues(p), keys) {
			w.Changes++
		}
		if !weighs {
			continue
		}
		first = append(first, p)
		if w.Patches < studyCollapseFrom {
			continue
		}
		if w.Patches == studyCollapseFrom {
			var err error
			if net, err = netOf(); err != nil {
				weighs = false
				continue
			}
			netBytes = net.ApproxBytes()
		}
		for _, held := range first {
			together += withoutOlderValues(held).ApproxBytes()
		}
		first = first[:0]
		if net.IsIdentity() || netBytes < together {
			return netTold(w, net, keys)
		}
	}
	return w
}

func netTold(w StudyWindowTold, net message.Patch, keys []string) StudyWindowTold {
	ends := netEnds(net, keys)
	w.Net, w.net, w.Changes = true, &ends, 0
	if form.TouchesStudyKeys(net, keys) {
		w.Changes = 1
	}
	return w
}

func withoutOlderValues(p message.Patch) message.Patch {
	set := map[string]json.RawMessage{}
	var removed []string
	for _, ent := range p.Entries() {
		if ent.IsRemoval() {
			removed = append(removed, ent.Key)
		} else {
			set[ent.Key] = ent.New
		}
	}
	return form.Build(form.Snapshot{}, set, removed)
}

func EncodeStudyRow(deltas map[string]livedoc.FormDelta, windows map[string]StudyWindowTold) (json.RawMessage, error) {
	row := make(map[string]studyRowEntry, len(deltas))
	carrier := map[string]string{}
	for path, d := range deltas {
		row[path] = studyRowEntry{FormDelta: d, Superseded: d.Superseded}
		if held, ok := carrier[d.Form]; !ok || path < held {
			carrier[d.Form] = path
		}
	}
	for fid, path := range carrier {
		w, ok := windows[fid]
		if !ok {
			continue
		}
		if w.net != nil {
			w.Told = toldBesideTheRow(deltas, fid, *w.net)
		}
		e := row[path]
		e.Window = &w
		row[path] = e
	}
	return json.Marshal(row)
}

func DecodeStudyRow(payload json.RawMessage) (StudyRow, error) {
	var entries map[string]studyRowEntry
	if err := json.Unmarshal(payload, &entries); err != nil {
		return StudyRow{}, err
	}
	row := StudyRow{Deltas: make(map[string]livedoc.FormDelta, len(entries)), Windows: map[string]StudyWindowTold{}}
	for path, e := range entries {
		d := e.FormDelta
		d.Superseded = e.Superseded
		row.Deltas[path] = d
		if e.Window != nil {
			row.Windows[d.Form] = *e.Window
		}
	}
	return row, nil
}

func (r StudyRow) Shown() map[string]livedoc.FormDelta {
	for fid, w := range r.Windows {
		livedoc.BoundStudyForm(r.Deltas, fid, w.Limit)
	}
	return r.Deltas
}

func netEnds(net message.Patch, keys []string) StudyEnds {
	ends := StudyEnds{Set: map[string]json.RawMessage{}}
	for _, ent := range net.Entries() {
		switch {
		case !form.StudyKeyShown(ent.Key, keys):
		case ent.IsRemoval():
			ends.Removed = append(ends.Removed, ent.Key)
		default:
			ends.Set[ent.Key] = ent.New
		}
	}
	slices.Sort(ends.Removed)
	return ends
}

func toldBesideTheRow(deltas map[string]livedoc.FormDelta, fid string, net StudyEnds) *StudyEnds {
	var w studyFold
	w.row(StudyRow{Deltas: deltas, Windows: map[string]StudyWindowTold{fid: {Patches: studyCollapseFrom, Net: true}}}, fid)
	ends := w.ends()
	if slices.Equal(ends.Removed, net.Removed) && maps.EqualFunc(ends.Set, net.Set, sameJSON) {
		return nil
	}
	return &net
}

type studyFold struct {
	older   map[string]json.RawMessage
	set     map[string]json.RawMessage
	removed map[string]bool
	count   StudyWindowTold
	rows    int
	dead    bool
	resync  bool
	fresh   bool
}

func (w *studyFold) row(r StudyRow, fid string) {
	if w.set == nil {
		w.older, w.set, w.removed = map[string]json.RawMessage{}, map[string]json.RawMessage{}, map[string]bool{}
	}
	told := false
	touched := map[string]bool{}
	paths := livedoc.ParentsFirst(r.Deltas, fid)
	for _, path := range paths {
		if d := r.Deltas[path]; changesAKey(d) && !d.Superseded {
			touched[strings.TrimPrefix(path, fid+".")] = true
		}
	}
	w.forgetUnder(touched)
	for _, path := range paths {
		d := r.Deltas[path]
		switch d.Event {
		case livedoc.FormElided:
			continue
		case livedoc.FormResync:
			w.resync = true
			continue
		case livedoc.FormDeleted:
			told, w.dead = true, true
			continue
		}
		told = true
		key := strings.TrimPrefix(path, fid+".")
		if _, seen := w.older[key]; !seen {
			w.older[key] = d.Prev
		}
		delete(w.set, key)
		delete(w.removed, key)
		switch {
		case d.Superseded:
		case d.Event == livedoc.FormRemoved:
			w.removed[key] = true
		default:
			w.set[key] = d.Value
		}
	}
	if own, ok := r.Windows[fid]; ok {
		w.add(own)
	} else if told {
		w.add(StudyWindowTold{Changes: 1, Patches: 1})
	}
}

func changesAKey(d livedoc.FormDelta) bool {
	return d.Event != livedoc.FormElided && d.Event != livedoc.FormResync && d.Event != livedoc.FormDeleted
}

func (w *studyFold) forgetUnder(touched map[string]bool) {
	if len(touched) == 0 {
		return
	}
	for key := range w.set {
		if livedoc.UnderAny(key, touched) {
			delete(w.set, key)
		}
	}
	for key := range w.removed {
		if livedoc.UnderAny(key, touched) {
			delete(w.removed, key)
		}
	}
}

func (w *studyFold) add(own StudyWindowTold) {
	w.rows++
	if w.rows == 1 {
		w.count = own
		return
	}
	w.count.Told = nil
	w.count.Changes += own.Changes
	w.count.Patches += own.Patches
	w.count.Net = w.count.Net || own.Net || w.count.Patches >= studyCollapseFrom
	if w.count.Net {
		w.count.Changes = min(w.count.Changes, 1)
	}
}

func (w *studyFold) ends() StudyEnds {
	if w.count.Told != nil {
		return *w.count.Told
	}
	ends := StudyEnds{Set: map[string]json.RawMessage{}}
	seen, above := map[string]bool{}, map[string]bool{}
	for key := range w.older {
		seen[key] = true
		for i := strings.LastIndexByte(key, '.'); i > 0; i = strings.LastIndexByte(key[:i], '.') {
			above[key[:i]] = true
		}
	}
	alone := func(key string) bool { return !above[key] && !livedoc.UnderAny(key, seen) }
	for key, v := range w.set {
		if older := w.older[key]; w.count.Net && older != nil && sameJSON(v, older) && alone(key) {
			continue
		}
		ends.Set[key] = v
	}
	for key := range w.removed {
		if w.count.Net && (w.fresh || w.older[key] == nil && alone(key)) {
			continue
		}
		ends.Removed = append(ends.Removed, key)
	}
	slices.Sort(ends.Removed)
	return ends
}

func (w *studyFold) patches() []message.Patch {
	ends := w.ends()
	said := slices.Concat(ends.Removed, slices.Collect(maps.Keys(ends.Set)))
	slices.Sort(said)
	change := map[string]message.Patch{}
	for _, key := range ends.Removed {
		change[key] = form.Build(form.Snapshot{}, nil, []string{key})
	}
	for key, v := range ends.Set {
		if w.count.Net && form.ShapeObject().Check(v) == nil {
			change[key] = replaceAt(strings.Split(key, "."), nil, false, v, true)
			continue
		}
		change[key] = form.Build(form.Snapshot{}, leavesStillHeld(key, v, said), nil)
	}
	var ps []message.Patch
	for _, key := range slices.Sorted(maps.Keys(change)) {
		ps = append(ps, change[key])
	}
	if w.dead {
		ps = append(ps, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KeyLibrettoAlive: json.RawMessage("false")}, nil))
	}
	return ps
}

func leavesStillHeld(key string, v json.RawMessage, said []string) map[string]json.RawMessage {
	under := key + "."
	first, _ := slices.BinarySearch(said, under)
	later := said[first:]
	if past := slices.IndexFunc(later, func(k string) bool { return !strings.HasPrefix(k, under) }); past >= 0 {
		later = later[:past]
	}
	held := map[string]json.RawMessage{}
	for _, leaf := range form.Build(form.Snapshot{}, map[string]json.RawMessage{key: v}, nil).Entries() {
		replaced := slices.ContainsFunc(later, func(k string) bool {
			return k == leaf.Key || strings.HasPrefix(leaf.Key, k+".") ||
				strings.HasPrefix(k, leaf.Key+".") && string(leaf.New) != "{}"
		})
		if !replaced {
			held[leaf.Key] = leaf.New
		}
	}
	return held
}

func sameJSON(a, b json.RawMessage) bool {
	return form.NewValue(a).Equal(form.NewValue(b))
}
