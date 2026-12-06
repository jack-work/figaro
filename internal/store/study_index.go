package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

type StudyEntry struct {
	From    uint64 `json:"from"`
	Dropped bool   `json:"dropped,omitempty"`
}

type StudyIndex struct {
	Studiers map[string]StudyEntry `json:"studiers"`
}

func (ix StudyIndex) Floor() (uint64, bool) {
	var floor uint64
	found := false
	for _, e := range ix.Studiers {
		if !found || e.From < floor {
			floor = e.From
		}
		found = true
	}
	return floor, found
}

var ErrStudyIndexUnreadable = errors.New("study index unreadable")

func (b *XwalBackend) studyIndexPath(source string) string {
	return filepath.Join(b.root, "_studiers", strings.TrimPrefix(source, "@")+".json")
}

func (b *XwalBackend) StudyIndexOf(source string) (StudyIndex, error) {
	b.studyIdxMu.Lock()
	defer b.studyIdxMu.Unlock()
	ix, err := b.studyIndexLocked(source)
	return StudyIndex{Studiers: maps.Clone(ix.Studiers)}, err
}

func (b *XwalBackend) studyIndexLocked(source string) (StudyIndex, error) {
	source = strings.TrimPrefix(source, "@")
	if ix, ok := b.studyIdx[source]; ok {
		return ix, nil
	}
	ix := StudyIndex{}
	raw, err := os.ReadFile(b.studyIndexPath(source))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
	default:
		if err := json.Unmarshal(raw, &ix); err != nil {
			return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
		}
		if ix.Studiers == nil {
			return StudyIndex{}, fmt.Errorf("%w: %s: missing studiers", ErrStudyIndexUnreadable, source)
		}
	}
	if ix.Studiers == nil {
		ix.Studiers = map[string]StudyEntry{}
	}
	if b.studyIdx == nil {
		b.studyIdx = map[string]StudyIndex{}
	}
	b.studyIdx[source] = ix
	return ix, nil
}

func (b *XwalBackend) editStudyIndex(source string, edit func(map[string]StudyEntry) bool) error {
	source = strings.TrimPrefix(source, "@")
	b.studyIdxMu.Lock()
	defer b.studyIdxMu.Unlock()
	ix, err := b.studyIndexLocked(source)
	if err != nil {
		return err
	}
	return b.writeStudyIndexLocked(source, ix.Studiers, edit)
}

func (b *XwalBackend) writeStudyIndexLocked(source string, cur map[string]StudyEntry, edit func(map[string]StudyEntry) bool) error {
	next := maps.Clone(cur)
	if next == nil {
		next = map[string]StudyEntry{}
	}
	if !edit(next) {
		return nil
	}
	path := b.studyIndexPath(source)
	if len(next) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := writeJSONSynced(path, StudyIndex{Studiers: next}); err != nil {
		return err
	}
	if b.studyIdx == nil {
		b.studyIdx = map[string]StudyIndex{}
	}
	b.studyIdx[source] = StudyIndex{Studiers: next}
	return nil
}

func writeJSONSynced(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (b *XwalBackend) retainStudy(source, studier string, from uint64) (added bool, err error) {
	studier = strings.TrimPrefix(studier, "@")
	err = b.editStudyIndex(source, func(s map[string]StudyEntry) bool {
		if e, ok := s[studier]; ok {
			if !e.Dropped {
				return false
			}
			s[studier] = StudyEntry{From: min(e.From, from)}
			return true
		}
		s[studier] = StudyEntry{From: from}
		added = true
		return true
	})
	return added, err
}

func (b *XwalBackend) releaseStudy(source, studier string) error {
	studier = strings.TrimPrefix(studier, "@")
	return b.editStudyIndex(source, func(s map[string]StudyEntry) bool {
		if _, ok := s[studier]; !ok {
			return false
		}
		delete(s, studier)
		return true
	})
}

func (b *XwalBackend) dropStudy(source, studier string) error {
	studier = strings.TrimPrefix(studier, "@")
	return b.editStudyIndex(source, func(s map[string]StudyEntry) bool {
		e, ok := s[studier]
		if !ok || e.Dropped {
			return false
		}
		e.Dropped = true
		s[studier] = e
		return true
	})
}

func (b *XwalBackend) DroppedStudies() map[string][]string {
	out := map[string][]string{}
	for _, source := range b.indexedSources() {
		ix, err := b.StudyIndexOf(source)
		if err != nil {
			continue
		}
		for id, e := range ix.Studiers {
			if e.Dropped {
				out[id] = append(out[id], source)
			}
		}
	}
	return out
}

func (b *XwalBackend) SettleDroppedStudy(studier, source string) error {
	return b.editStudyIndex(source, func(s map[string]StudyEntry) bool {
		id := strings.TrimPrefix(studier, "@")
		if e, ok := s[id]; !ok || !e.Dropped {
			return false
		}
		delete(s, id)
		return true
	})
}

func (b *XwalBackend) studyStart(studier, source string) uint64 {
	if log, err := b.OpenFigIR(studier); err == nil {
		for _, e := range log.Read() {
			if v, ok := e.StudyVersions[source]; ok && v > 0 {
				return v
			}
		}
	}
	if x, err := b.store.openNode(source); err == nil {
		defer x.Close()
		first, last, _ := x.ChannelBounds(chanForm)
		if last > 0 {
			return max(first, 1)
		}
	}
	return 0
}

func (b *XwalBackend) inheritStudies(parent, child string) {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	snap, err := b.FormState(child)
	if err != nil {
		return
	}
	for _, source := range studiesOf(snap) {
		ix, err := b.StudyIndexOf(source)
		e, ok := ix.Studiers[strings.TrimPrefix(parent, "@")]
		from := e.From
		if err != nil || !ok {
			from = b.studyStart(child, source)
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
	Rebuilt int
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
		studiers := map[string]string{}
		for _, id := range want[source] {
			studiers[strings.TrimPrefix(id, "@")] = id
		}
		b.studyIdxMu.Lock()
		ix, err := b.studyIndexLocked(source)
		if err != nil {
			audit.Rebuilt++
			ix = StudyIndex{}
		}
		_ = b.writeStudyIndexLocked(source, ix.Studiers, func(s map[string]StudyEntry) bool {
			changed := err != nil
			for id, e := range s {
				if _, declared := studiers[id]; !declared && !e.Dropped {
					delete(s, id)
					audit.Removed++
					changed = true
				}
			}
			for bare, id := range studiers {
				if _, ok := s[bare]; !ok {
					s[bare] = StudyEntry{From: b.studyStart(id, sourceID(b, source))}
					audit.Added++
					changed = true
				}
			}
			return changed
		})
		b.studyIdxMu.Unlock()
	}
	return audit
}

func sourceID(b *XwalBackend, bare string) string {
	if id, ok := b.liveSource(bare); ok {
		return id
	}
	return "@" + bare
}

func (b *XwalBackend) indexedSources() []string {
	ents, err := os.ReadDir(filepath.Join(b.root, "_studiers"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		name := e.Name()
		if strings.HasSuffix(name, ".cursors.json") {
			continue
		}
		if id, ok := strings.CutSuffix(name, ".json"); ok {
			out = append(out, id)
		}
	}
	return out
}
