package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/internal/progress"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/rpc"
)

type StudyEntry struct {
	From    uint64 `json:"from"`
	Dropped bool   `json:"dropped,omitempty"`
}

type StudyIndex struct {
	Studiers map[string]StudyEntry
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

const FormChannel = chanForm

func studyIndexRoot(root string) string {
	return filepath.Join(root, "_studiers")
}

func (b *XwalBackend) studyIndexDir(source string) string {
	return filepath.Join(studyIndexRoot(b.root), strings.TrimPrefix(source, "@"))
}

func (b *XwalBackend) StudiesKeptBy(studier string) []string {
	sources, err := os.ReadDir(studyIndexRoot(b.root))
	if err != nil {
		return nil
	}
	name := strings.TrimPrefix(studier, "@") + ".json"
	var kept []string
	for _, src := range sources {
		if !src.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(studyIndexRoot(b.root), src.Name(), name)); err == nil {
			kept = append(kept, sourceID(b, src.Name()))
		}
	}
	return kept
}

func (b *XwalBackend) studyEntryPath(source, studier string) string {
	return filepath.Join(b.studyIndexDir(source), strings.TrimPrefix(studier, "@")+".json")
}

func (b *XwalBackend) studyRebasePath(source, studier string) string {
	return filepath.Join(b.studyIndexDir(source), strings.TrimPrefix(studier, "@")+".rebase")
}

func (b *XwalBackend) StudyRebaseOwed(studier, source string) bool {
	if checkIndexIDs(source, studier) != nil {
		return false
	}
	_, err := os.Stat(b.studyRebasePath(source, studier))
	return err == nil
}

func (b *XwalBackend) MarkStudyRebase(studier, source string, owed bool) error {
	if err := checkIndexIDs(source, studier); err != nil {
		return err
	}
	path := b.studyRebasePath(source, studier)
	if !owed {
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		return syncDir(filepath.Dir(path))
	}
	return writeJSONSynced(path, struct{}{})
}

func checkIndexIDs(ids ...string) error {
	for _, id := range ids {
		if err := rpc.ValidateAriaID(id); err != nil {
			return fmt.Errorf("study index: %w", err)
		}
		if bare := strings.TrimPrefix(id, "@"); bare == "" || strings.Contains(bare, "@") {
			return fmt.Errorf("study index: %q is not a node id", id)
		}
	}
	return nil
}

func (b *XwalBackend) StudyIndexOf(source string) (StudyIndex, error) {
	if err := checkIndexIDs(source); err != nil {
		return StudyIndex{}, err
	}
	ix := StudyIndex{Studiers: map[string]StudyEntry{}}
	dir := b.studyIndexDir(source)
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return ix, nil
	}
	if err != nil {
		return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
	}
	if hook := b.indexListed; hook != nil {
		hook(source)
	}
	for _, ent := range ents {
		studier, ok := strings.CutSuffix(ent.Name(), ".json")
		if !ok {
			continue
		}
		e, err := readStudyEntry(filepath.Join(dir, ent.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
		}
		ix.Studiers[studier] = e
	}
	return ix, nil
}

func readStudyEntry(path string) (StudyEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return StudyEntry{}, err
	}
	var e StudyEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return StudyEntry{}, err
	}
	return e, nil
}

func (b *XwalBackend) studyEntry(source, studier string) (StudyEntry, bool, error) {
	if err := checkIndexIDs(source, studier); err != nil {
		return StudyEntry{}, false, err
	}
	e, err := readStudyEntry(b.studyEntryPath(source, studier))
	if errors.Is(err, os.ErrNotExist) {
		return StudyEntry{}, false, nil
	}
	return e, err == nil, err
}

func (b *XwalBackend) putStudyEntry(source, studier string, e StudyEntry) error {
	if err := checkIndexIDs(source, studier); err != nil {
		return err
	}
	return writeJSONSynced(b.studyEntryPath(source, studier), e)
}

func (b *XwalBackend) removeStudyEntry(source, studier string) error {
	if err := checkIndexIDs(source, studier); err != nil {
		return err
	}
	path := b.studyEntryPath(source, studier)
	os.Remove(b.studyRebasePath(source, studier))
	if hook := b.entryRemoving; hook != nil {
		hook(source, studier)
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncDir(filepath.Dir(path))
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
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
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
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (b *XwalBackend) retainStudy(source, studier string, from uint64) (added bool, err error) {
	e, ok, err := b.studyEntry(source, studier)
	switch {
	case err != nil:
		return false, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
	case ok && !e.Dropped:
		return false, nil
	case ok:
		return false, b.putStudyEntry(source, studier, StudyEntry{From: min(e.From, from)})
	}
	return true, b.putStudyEntry(source, studier, StudyEntry{From: from})
}

func (b *XwalBackend) releaseStudy(source, studier string) error {
	return b.removeStudyEntry(source, studier)
}

func (b *XwalBackend) dropStudy(source, studier string) error {
	if err := b.MarkStudyRebase(studier, source, false); err != nil {
		return err
	}
	e, ok, err := b.studyEntry(source, studier)
	if err != nil || !ok || e.Dropped {
		return err
	}
	e.Dropped = true
	return b.putStudyEntry(source, studier, e)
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
	e, ok, err := b.studyEntry(source, studier)
	if err != nil || !ok || !e.Dropped {
		return err
	}
	if b.studierDeclares(studier, source) {
		e.Dropped = false
		return b.putStudyEntry(source, studier, e)
	}
	if err := b.releasePin(source, studier); err != nil {
		return err
	}
	b.repinIfDeclared(source, studier)
	return nil
}

func (b *XwalBackend) releasePin(source, studier string) error {
	ix, err := b.StudyIndexOf(source)
	if err != nil {
		return err
	}
	_, mine := ix.Studiers[strings.TrimPrefix(studier, "@")]
	last := mine && len(ix.Studiers) == 1
	if last {
		b.repinDeclared(source, studier)
	}
	if err := b.releaseStudy(source, studier); err != nil {
		return err
	}
	if after, err := b.StudyIndexOf(source); err == nil && len(after.Studiers) == 0 && !last {
		b.repinDeclared(source, studier)
	}
	return nil
}

func (b *XwalBackend) repinDeclared(source, except string) bool {
	declared, _ := b.studiersBySource()
	return b.repinStudiers(source, except, declared[strings.TrimPrefix(source, "@")])
}

func (b *XwalBackend) repinStudiers(source, except string, declared []string) bool {
	except = strings.TrimPrefix(except, "@")
	kept := false
	for _, id := range declared {
		bare := strings.TrimPrefix(id, "@")
		if bare == except {
			continue
		}
		if _, err := b.retainStudy(source, bare, b.studyStart(id, sourceID(b, source))); err != nil {
			slog.Warn("study index: a declared studier not re-pinned", "aria", id, "form", source, "err", err)
		}
		kept = true
	}
	return kept
}

func (b *XwalBackend) studyStart(studier, source string) uint64 {
	return b.studyStartFrom(b.readStudyStamps(studier).first, source)
}

func (b *XwalBackend) studyStartIn(reads map[string]studyStampsRead, studier, source string) uint64 {
	return b.studyStartFrom(b.studyStampsIn(reads, studier).first, source)
}

func (b *XwalBackend) studyStartFrom(first map[string]uint64, source string) uint64 {
	if v := first[source]; v > 0 {
		return v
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
	snap, err := b.FormState(child)
	if err != nil {
		return
	}
	for _, source := range studiesOf(snap) {
		e, ok, err := b.studyEntry(source, parent)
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
		if err := b.releasePin(source, ariaID); err != nil {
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
	return b.reconcileStudyIndex(map[string]studyStampsRead{})
}

func (b *XwalBackend) reconcileStudyIndex(starts map[string]studyStampsRead) StudyIndexAudit {
	want, _ := b.studiersBySource()
	var audit StudyIndexAudit
	sources := map[string]bool{}
	for s := range want {
		sources[s] = true
	}
	for _, s := range b.indexedSources() {
		sources[s] = true
	}
	for source := range sources {
		progress.Bump(1)
		audit.Sources++
		declared := map[string]string{}
		for _, id := range want[source] {
			declared[strings.TrimPrefix(id, "@")] = id
		}
		b.reconcileSource(source, declared, starts, &audit)
	}
	return audit
}

func (b *XwalBackend) reconcileSource(source string, declared map[string]string, starts map[string]studyStampsRead, audit *StudyIndexAudit) {
	if err := checkIndexIDs(source); err != nil {
		slog.Warn("study index: a source with no node id is skipped", "form", source, "err", err)
		return
	}
	dir := b.studyIndexDir(source)
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("study index: unreadable, the floor stays as it was", "form", source, "err", err)
		return
	}
	held := map[string]bool{}
	for _, ent := range ents {
		studier, ok := strings.CutSuffix(ent.Name(), ".json")
		if !ok || checkIndexIDs(studier) != nil {
			continue
		}
		_, isDeclared := declared[studier]
		e, err := readStudyEntry(filepath.Join(dir, ent.Name()))
		if err != nil {
			rebuilt := StudyEntry{From: b.studyStartIn(starts, studier, sourceID(b, source)), Dropped: !isDeclared}
			if werr := b.putStudyEntry(source, studier, rebuilt); werr != nil {
				slog.Warn("study index: an unreadable entry not rebuilt", "form", source, "aria", studier, "err", werr)
			} else {
				audit.Rebuilt++
			}
			held[studier] = true
			continue
		}
		if !isDeclared && !e.Dropped {
			removed, err := b.removeStrayEntry(source, studier)
			if err != nil {
				slog.Warn("study index: a stray entry not removed", "form", source, "aria", studier, "err", err)
			}
			if removed {
				audit.Removed++
				continue
			}
		}
		held[studier] = true
	}
	for bare, id := range declared {
		if held[bare] {
			continue
		}
		if err := b.putStudyEntry(source, bare, StudyEntry{From: b.studyStartIn(starts, id, sourceID(b, source))}); err != nil {
			slog.Warn("study index: a declared studier not indexed", "form", source, "aria", id, "err", err)
			continue
		}
		audit.Added++
	}
}

func (b *XwalBackend) removeStrayEntry(source, studier string) (bool, error) {
	if b.studierDeclares(studier, source) {
		return false, nil
	}
	if err := b.removeStudyEntry(source, studier); err != nil {
		return false, err
	}
	return !b.repinIfDeclared(source, studier), nil
}

func (b *XwalBackend) repinIfDeclared(source, studier string) bool {
	if !b.studierDeclares(studier, source) {
		return false
	}
	id := sourceID(b, strings.TrimPrefix(studier, "@"))
	if _, err := b.retainStudy(source, studier, b.studyStart(id, sourceID(b, source))); err != nil {
		slog.Warn("study index: a studier that declared again not re-pinned", "aria", id, "form", source, "err", err)
	}
	return true
}

func (b *XwalBackend) studierDeclares(studier, source string) bool {
	id, live := b.liveSource(strings.TrimPrefix(studier, "@"))
	if !live {
		return false
	}
	snap, err := b.FormState(id)
	if err != nil {
		return true
	}
	want := strings.TrimPrefix(source, "@")
	return slices.ContainsFunc(studiesOf(snap), func(s string) bool { return strings.TrimPrefix(s, "@") == want })
}

func sourceID(b *XwalBackend, bare string) string {
	if id, ok := b.liveSource(bare); ok {
		return id
	}
	return "@" + bare
}

func (b *XwalBackend) indexedSources() []string {
	ents, err := os.ReadDir(studyIndexRoot(b.root))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}
