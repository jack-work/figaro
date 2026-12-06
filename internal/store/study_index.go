package store

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type StudyIndex struct {
	Studiers map[string]uint64 `json:"studiers"`
}

func (ix StudyIndex) Floor() (uint64, bool) {
	if len(ix.Studiers) == 0 {
		return 0, false
	}
	return slices.Min(slices.Collect(maps.Values(ix.Studiers))), true
}

func (b *XwalBackend) studyIndexPath(source string) string {
	return filepath.Join(b.root, "_studiers", strings.TrimPrefix(source, "@")+".json")
}

func (b *XwalBackend) StudyIndexOf(source string) StudyIndex {
	b.studyIdxMu.Lock()
	defer b.studyIdxMu.Unlock()
	return StudyIndex{Studiers: maps.Clone(b.studyIndexLocked(source).Studiers)}
}

func (b *XwalBackend) studyIndexLocked(source string) StudyIndex {
	source = strings.TrimPrefix(source, "@")
	if ix, ok := b.studyIdx[source]; ok {
		return ix
	}
	ix := StudyIndex{}
	if got, err := readJSON[StudyIndex](b.studyIndexPath(source)); err == nil && got != nil {
		ix = *got
	}
	if ix.Studiers == nil {
		ix.Studiers = map[string]uint64{}
	}
	if b.studyIdx == nil {
		b.studyIdx = map[string]StudyIndex{}
	}
	b.studyIdx[source] = ix
	return ix
}

func (b *XwalBackend) editStudyIndex(source string, edit func(map[string]uint64) bool) error {
	source = strings.TrimPrefix(source, "@")
	b.studyIdxMu.Lock()
	defer b.studyIdxMu.Unlock()
	ix := b.studyIndexLocked(source)
	next := maps.Clone(ix.Studiers)
	if !edit(next) {
		return nil
	}
	path := b.studyIndexPath(source)
	if len(next) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := writeJSON(path, StudyIndex{Studiers: next}); err != nil {
		return err
	}
	b.studyIdx[source] = StudyIndex{Studiers: next}
	return nil
}

func (b *XwalBackend) retainStudy(source, studier string, from uint64) (added bool, err error) {
	studier = strings.TrimPrefix(studier, "@")
	err = b.editStudyIndex(source, func(s map[string]uint64) bool {
		if _, ok := s[studier]; ok {
			return false
		}
		s[studier] = from
		added = true
		return true
	})
	return added, err
}

func (b *XwalBackend) releaseStudy(source, studier string) error {
	studier = strings.TrimPrefix(studier, "@")
	return b.editStudyIndex(source, func(s map[string]uint64) bool {
		if _, ok := s[studier]; !ok {
			return false
		}
		delete(s, studier)
		return true
	})
}

func (b *XwalBackend) inheritStudies(parent, child string) {
	snap, err := b.FormState(child)
	if err != nil {
		return
	}
	for _, source := range studiesOf(snap) {
		from, ok := b.StudyIndexOf(source).Studiers[strings.TrimPrefix(parent, "@")]
		if !ok {
			from = 0
		}
		if _, err := b.retainStudy(source, child, from); err != nil {
			slog.Warn("fork: study index not written", "aria", child, "form", source, "err", err)
		}
	}
}

func (b *XwalBackend) releaseStudies(ariaID string) {
	snap, err := b.FormState(ariaID)
	if err != nil {
		return
	}
	for _, source := range studiesOf(snap) {
		if err := b.releaseStudy(source, ariaID); err != nil {
			slog.Warn("purge: study index not written", "aria", ariaID, "form", source, "err", err)
		}
	}
}

type StudyIndexAudit struct {
	Sources int
	Added   int
	Removed int
}

func (b *XwalBackend) ReconcileStudyIndex() StudyIndexAudit {
	want := b.studiersBySource()
	var audit StudyIndexAudit
	sources := map[string]bool{}
	for s := range want {
		sources[s] = true
	}
	for _, s := range b.indexedSources() {
		sources[s] = true
	}
	for source := range sources {
		audit.Sources++
		studiers := map[string]bool{}
		for _, id := range want[source] {
			studiers[strings.TrimPrefix(id, "@")] = true
		}
		_ = b.editStudyIndex(source, func(s map[string]uint64) bool {
			changed := false
			for id := range s {
				if !studiers[id] {
					delete(s, id)
					audit.Removed++
					changed = true
				}
			}
			for id := range studiers {
				if _, ok := s[id]; !ok {
					s[id] = 0
					audit.Added++
					changed = true
				}
			}
			return changed
		})
	}
	return audit
}

func (b *XwalBackend) indexedSources() []string {
	ents, err := os.ReadDir(filepath.Join(b.root, "_studiers"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			out = append(out, id)
		}
	}
	return out
}
