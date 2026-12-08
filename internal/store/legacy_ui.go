package store

import (
	"encoding/json"
	"fmt"
	"github.com/jack-work/figaro/internal/progress"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
)

func (b *XwalBackend) materializeLegacyUI() (LibrettosOut, error) {
	var rep LibrettosOut
	for _, t := range b.store.trunks.ListLight() {
		if t.Kind != string(kindConversation) {
			continue
		}
		mark := "rows/" + t.ID
		if b.foldDone(mark) {
			continue
		}
		b.foldReached("materialize:" + t.ID)
		n, err := b.materializeLegacyAria(t.ID)
		if err != nil {
			return rep, err
		}
		rep.Materialized += n.Materialized
		rep.Swept += n.Swept
		rep.StampsDropped += n.StampsDropped
		if err := b.markFoldDone(mark); err != nil {
			return rep, err
		}
	}
	b.closeLegacyReaders()
	return rep, nil
}

type legacyRecord struct {
	lt      uint64
	role    message.Role
	form    uint64
	stamped map[string]uint64
}

func (b *XwalBackend) materializeLegacyAria(id string) (LibrettosOut, error) {
	var rep LibrettosOut
	var records []legacyRecord
	if err := b.rawIR(id, func(lt uint64, role message.Role, cursors map[string]uint64) bool {
		r := legacyRecord{lt: lt, role: role, form: cursors[chanForm]}
		for k, v := range cursors {
			if source, ok := strings.CutPrefix(k, legacyCursorPrefix); ok {
				if r.stamped == nil {
					r.stamped = map[string]uint64{}
				}
				r.stamped[source] = v
			}
		}
		records = append(records, r)
		return true
	}); err != nil {
		return rep, err
	}
	swept := map[string]bool{}
	present := map[string]bool{}
	for _, r := range records {
		for source := range r.stamped {
			if swept[source] || present[source] {
				continue
			}
			if _, ok := b.legacyHusk(source); ok {
				present[source] = true
			} else {
				swept[source] = true
			}
		}
	}
	rep.Materialized, rep.Swept = len(present), len(swept)
	if len(present) == 0 {
		for _, r := range records {
			rep.StampsDropped += len(r.stamped)
		}
		return rep, nil
	}
	ui, err := b.OpenStudyDeltas(id)
	if err != nil {
		return rep, err
	}
	last := map[string]uint64{}
	for _, r := range records {
		progress.Bump(1)
		prev := last
		last = cloneVersions(last)
		advanced := false
		for source, version := range r.stamped {
			if swept[source] {
				rep.StampsDropped++
				continue
			}
			if version > last[source] {
				last[source] = version
				advanced = true
			}
		}
		if !advanced || r.role == message.RoleGenesis {
			continue
		}
		if _, exists := ui.Lookup(r.lt); exists {
			continue
		}
		bound, err := b.FormStateAt(id, r.form)
		if err != nil {
			return rep, fmt.Errorf("legacy UI %s LT %d: bound form: %w", id, r.lt, err)
		}
		deltas := map[string]livedoc.FormDelta{}
		for source, upTo := range r.stamped {
			after := prev[source]
			if swept[source] || upTo <= after {
				continue
			}
			f, _ := b.legacyHusk(source)
			ps, err := legacyWindow(f, after, upTo)
			if err != nil {
				return rep, fmt.Errorf("legacy UI %s LT %d: libretto %s%s (%d,%d]: %w", id, r.lt, legacyLibrettoPrefix, strings.TrimPrefix(source, "@"), after, upTo, err)
			}
			kind := livedoc.FormStudied
			if f.Read().Snapshot.Has("target-aria") {
				kind = livedoc.FormRole
			}
			for _, vp := range ps {
				livedoc.FoldStudy(deltas, source, kind, form.StudyKeys(bound, source), studyPatch(vp.Patch))
			}
		}
		deltas = livedoc.BoundStudyDeltas(deltas, form.ReadDeltaLimits(bound))
		raw, err := json.Marshal(deltas)
		if err != nil {
			return rep, err
		}
		if err := b.PutStudyRow(id, r.lt, raw); err != nil {
			return rep, err
		}
		b.foldReached("row")
	}
	return rep, nil
}

func cloneVersions(cur map[string]uint64) map[string]uint64 {
	next := make(map[string]uint64, len(cur))
	for k, v := range cur {
		next[k] = v
	}
	return next
}

func legacyWindow(f *Form, after, upTo uint64) ([]VersionedPatch, error) {
	if after == 0 {
		snap, err := f.StateAt(upTo)
		if err != nil {
			return nil, err
		}
		return []VersionedPatch{{Version: upTo, Patch: snap.Diff(form.Snapshot{})}}, nil
	}
	return f.PatchesBetween(after, upTo)
}

func (b *XwalBackend) closeLegacyReaders() {
	b.modelsMu.Lock()
	defer b.modelsMu.Unlock()
	for _, f := range b.legacy {
		f.Close()
	}
	b.legacy = nil
}
