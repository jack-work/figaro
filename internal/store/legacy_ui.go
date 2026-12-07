package store

import (
	"encoding/json"
	"fmt"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
)

func (b *XwalBackend) materializeLegacyUI() error {
	for _, n := range b.store.Conversations() {
		log, err := b.OpenFigIR(n.ID)
		if err != nil {
			return err
		}
		ui, err := b.OpenStudyDeltas(n.ID)
		if err != nil {
			return err
		}
		last := map[string]uint64{}
		for _, e := range log.Read() {
			prev := last
			last = cloneVersions(last)
			advanced := false
			for source, version := range e.StudyVersions {
				if version > last[source] {
					last[source] = version
					advanced = true
				}
			}
			if !advanced || e.Payload.Role == message.RoleGenesis {
				continue
			}
			if _, exists := ui.Lookup(e.LT); exists {
				continue
			}
			bound, err := b.FormStateAt(n.ID, e.FormChannelVersion)
			if err != nil {
				return fmt.Errorf("legacy UI %s LT %d: bound form: %w", n.ID, e.LT, err)
			}
			deltas := map[string]livedoc.FormDelta{}
			for source, upTo := range e.StudyVersions {
				after := prev[source]
				if upTo <= after {
					continue
				}
				f, ok := b.legacyHusk(source)
				if !ok {
					return fmt.Errorf("legacy UI %s LT %d: libretto for %s missing", n.ID, e.LT, source)
				}
				ps, err := legacyWindow(f, after, upTo)
				if err != nil {
					return fmt.Errorf("legacy UI %s LT %d: %s (%d,%d]: %w", n.ID, e.LT, source, after, upTo, err)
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
				return err
			}
			if err := b.PutStudyRow(n.ID, e.LT, raw); err != nil {
				return err
			}
		}
	}
	b.closeLegacyReaders()
	return nil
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
