package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/internal/progress"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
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
	bare := strings.TrimPrefix(studier, "@")
	var kept []string
	for _, source := range b.indexedSources() {
		if ix, err := b.StudyIndexOf(source); err == nil {
			if _, ok := ix.Studiers[bare]; ok {
				kept = append(kept, sourceID(b, source))
			}
		}
	}
	return kept
}

const (
	studierPrefix        = "studier."
	presentUnreadableKey = "unreadable"
)

func studierKey(studier string) string { return studierPrefix + strings.TrimPrefix(studier, "@") }

func studierSet(present form.Snapshot) (StudyIndex, error) {
	if raw, ok := present.Get(presentUnreadableKey); ok {
		return StudyIndex{}, fmt.Errorf("%w: %s", ErrStudyIndexUnreadable, raw)
	}
	return studierEntries(present)
}

func studierEntries(present form.Snapshot) (StudyIndex, error) {
	ix := StudyIndex{Studiers: map[string]StudyEntry{}}
	for path, raw := range present.All() {
		rest, ok := strings.CutPrefix(path, studierPrefix)
		if !ok {
			continue
		}
		id, field, _ := strings.Cut(rest, ".")
		e := ix.Studiers[id]
		var err error
		switch field {
		case "from":
			err = json.Unmarshal(raw, &e.From)
		case "dropped":
			err = json.Unmarshal(raw, &e.Dropped)
		}
		if err != nil {
			return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, path, err)
		}
		ix.Studiers[id] = e
	}
	return ix, nil
}

func studiedIn(present form.Snapshot) bool {
	for path := range present.All() {
		if strings.HasPrefix(path, studierPrefix) || path == presentUnreadableKey {
			return true
		}
	}
	return false
}

func studierAt(present form.Snapshot, studier string) (StudyEntry, bool, error) {
	raw, ok := present.Get(studierKey(studier))
	if !ok {
		return StudyEntry{}, false, nil
	}
	var e StudyEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return StudyEntry{}, false, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, studierKey(studier), err)
	}
	return e, true, nil
}

func studierPatch(present form.Snapshot, studier string, e *StudyEntry) (form.Patch, error) {
	key := studierKey(studier)
	base := form.Snapshot{}
	if old, ok := present.Get(key); ok {
		base = base.SetPath(key, old)
	}
	if e == nil {
		return form.Build(base.SetPath(studierPrefix+"~", json.RawMessage("0")), nil, []string{key}), nil
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return form.Patch{}, err
	}
	return form.Build(base, map[string]json.RawMessage{key: raw}, nil), nil
}

func (b *XwalBackend) presentOf(source string) (form.Snapshot, error) {
	return b.presentAt(source, (*Form).Present)
}

func (b *XwalBackend) headPresentOf(source string) (form.Snapshot, error) {
	return b.presentAt(source, (*Form).HeadPresent)
}

func (b *XwalBackend) presentAt(source string, view func(*Form) (form.Snapshot, uint64)) (form.Snapshot, error) {
	id := sourceID(b, strings.TrimPrefix(source, "@"))
	b.mu.Lock()
	f := b.forms[id]
	b.mu.Unlock()
	if f != nil {
		present, _ := view(f)
		return present, nil
	}
	present, _, err := loadPresent(b.wrappedPresent(b.store.presentFile(id)))
	return present, err
}

var errSourceGone = errors.New("study index: the source is gone")

func (b *XwalBackend) studiedSource(source string) (string, bool) {
	if reserved := "@" + strings.TrimPrefix(source, "@"); isReservedForm(reserved) {
		return reserved, true
	}
	return b.liveSource(strings.TrimPrefix(source, "@"))
}

func (b *XwalBackend) studierWrite(source string, decide Decision) error {
	for {
		f, t, err := b.submitStudierWrite(source, decide)
		if err == nil {
			_, err = f.AwaitWrite(context.Background(), t)
		}
		if !errors.Is(err, ErrFormClosed) {
			return err
		}
	}
}

func (b *XwalBackend) submitStudierWrite(source string, decide Decision) (*Form, Ticket, error) {
	id, live := b.studiedSource(source)
	if !live {
		return nil, Ticket{}, errSourceGone
	}
	f, err := b.form(id)
	if err != nil {
		if _, live := b.studiedSource(source); !live {
			err = errSourceGone
		}
		return nil, Ticket{}, err
	}
	t, err := f.SubmitWrite(FormWrite{Decide: decide})
	return f, t, err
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
	return b.studyIndexAt(source, b.presentOf)
}

func (b *XwalBackend) keptStudyIndexOf(source string) (StudyIndex, error) {
	return b.studyIndexAt(source, b.headPresentOf)
}

func (b *XwalBackend) studyIndexAt(source string, presentOf func(string) (form.Snapshot, error)) (StudyIndex, error) {
	if err := checkIndexIDs(source); err != nil {
		return StudyIndex{}, err
	}
	present, err := presentOf(source)
	if err != nil {
		return StudyIndex{}, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
	}
	ix, err := studierSet(present)
	if err != nil {
		return StudyIndex{}, fmt.Errorf("%s: %w", source, err)
	}
	return ix, nil
}

func (b *XwalBackend) studyEntry(source, studier string) (StudyEntry, bool, error) {
	if err := checkIndexIDs(source); err != nil {
		return StudyEntry{}, false, err
	}
	present, err := b.presentOf(source)
	if err != nil {
		return StudyEntry{}, false, fmt.Errorf("%w: %s: %w", ErrStudyIndexUnreadable, source, err)
	}
	if why, lost := present.Get(presentUnreadableKey); lost {
		return StudyEntry{}, false, fmt.Errorf("%w: %s: %s", ErrStudyIndexUnreadable, source, why)
	}
	return studierAt(present, studier)
}

func (b *XwalBackend) putStudyEntry(source, studier string, e StudyEntry) error {
	if err := checkIndexIDs(source, studier); err != nil {
		return err
	}
	return b.studierWrite(source, func(patched, present form.Snapshot) (form.Patch, form.Patch, error) {
		if _, held, err := studierAt(present, studier); err != nil {
			return form.Patch{}, form.Patch{}, err
		} else if !held && sealedForUnlink(patched) {
			return form.Patch{}, form.Patch{}, ErrFormSealed
		}
		p, err := studierPatch(present, studier, &e)
		return form.Patch{}, p, err
	})
}

func whateverItSays(StudyEntry) bool { return true }

func whileDropped(e StudyEntry) bool { return e.Dropped }

func (b *XwalBackend) removeStudyEntry(source, studier string, goes func(StudyEntry) bool) error {
	if err := checkIndexIDs(source, studier); err != nil {
		return err
	}
	if hook := b.entryRemoving; hook != nil {
		hook(source, studier)
	}
	kept := false
	err := b.studierWrite(source, b.unlessUnlinking(source, func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
		e, held, err := studierAt(present, studier)
		if kept = err == nil && held && !goes(e); err != nil || !held || kept {
			return form.Patch{}, form.Patch{}, err
		}
		p, err := studierPatch(present, studier, nil)
		return form.Patch{}, p, err
	}))
	if err != nil && !errors.Is(err, errSourceGone) {
		return err
	}
	if kept {
		return nil
	}
	if err := os.Remove(b.studyRebasePath(source, studier)); err == nil {
		_ = syncDir(b.studyIndexDir(source))
	}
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
	return b.submitRetain(source, studier, from).await()
}

type pendingRetain struct {
	source string
	submit func() (*Form, Ticket, error)
	doubt  func(...string)
	form   *Form
	ticket Ticket
	added  bool
	err    error
}

func (b *XwalBackend) submitRetain(source, studier string, from uint64) *pendingRetain {
	r := &pendingRetain{source: source, doubt: b.doubtStudiersOf}
	if r.err = checkIndexIDs(source, studier); r.err != nil {
		return r
	}
	r.submit = func() (*Form, Ticket, error) {
		return b.submitStudierWrite(source, registerDecision(studier, from, &r.added))
	}
	r.form, r.ticket, r.err = r.submit()
	return r
}

func (r *pendingRetain) await() (bool, error) {
	err := r.answer()
	for errors.Is(err, ErrFormClosed) {
		r.form, r.ticket, r.err = r.submit()
		err = r.answer()
	}
	if errors.Is(err, errSourceGone) {
		return false, fmt.Errorf("%s: no such form: %w", r.source, ErrFormSealed)
	}
	if err != nil && r.submit != nil && !errors.Is(err, ErrFormSealed) {
		r.doubt(r.source)
	}
	return r.added && err == nil, err
}

func (r *pendingRetain) answer() error {
	if r.err != nil {
		return r.err
	}
	_, err := r.form.AwaitWrite(context.Background(), r.ticket)
	return err
}

func registerDecision(studier string, from uint64, added *bool) Decision {
	return func(patched, present form.Snapshot) (form.Patch, form.Patch, error) {
		*added = false
		if sealedForUnlink(patched) {
			return form.Patch{}, form.Patch{}, ErrFormSealed
		}
		e, held, err := studierAt(present, studier)
		switch {
		case err != nil:
			return form.Patch{}, form.Patch{}, err
		case held && !e.Dropped:
			return form.Patch{}, form.Patch{}, nil
		case held:
			e = StudyEntry{From: min(e.From, from)}
		default:
			e, *added = StudyEntry{From: from}, true
		}
		p, err := studierPatch(present, studier, &e)
		return form.Patch{}, p, err
	}
}

func droppedDecision(studier string, dropped bool) Decision {
	return func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
		e, held, err := studierAt(present, studier)
		if err != nil || !held || e.Dropped == dropped {
			return form.Patch{}, form.Patch{}, err
		}
		e.Dropped = dropped
		p, err := studierPatch(present, studier, &e)
		return form.Patch{}, p, err
	}
}

func (b *XwalBackend) unlessUnlinking(source string, decide Decision) Decision {
	id := sourceID(b, strings.TrimPrefix(source, "@"))
	return func(patched, present form.Snapshot) (form.Patch, form.Patch, error) {
		if sealedForUnlink(patched) && b.goingNow(id) {
			return form.Patch{}, form.Patch{}, nil
		}
		return decide(patched, present)
	}
}

func (b *XwalBackend) markStudierDropped(source, studier string, dropped bool) error {
	err := b.studierWrite(source, b.unlessUnlinking(source, droppedDecision(studier, dropped)))
	if errors.Is(err, errSourceGone) {
		return nil
	}
	return err
}

func (b *XwalBackend) dropStudy(source, studier string) error {
	if err := b.MarkStudyRebase(studier, source, false); err != nil {
		return err
	}
	return b.markStudierDropped(source, studier, true)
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
		return b.markStudierDropped(source, studier, false)
	}
	if err := b.releasePin(source, studier, whileDropped); err != nil {
		return err
	}
	b.repinIfDeclared(source, studier)
	return nil
}

func (b *XwalBackend) releasePin(source, studier string, goes func(StudyEntry) bool) error {
	ix, err := b.StudyIndexOf(source)
	if err != nil {
		return err
	}
	_, mine := ix.Studiers[strings.TrimPrefix(studier, "@")]
	last := mine && len(ix.Studiers) == 1
	if last {
		b.repinDeclared(source, studier)
	}
	if err := b.removeStudyEntry(source, studier, goes); err != nil {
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
	declared, err := b.studiesOfBoundForm(child)
	if err != nil {
		b.doubtAllStudiers()
		slog.Warn("fork: its studies cannot be read and are not indexed", "aria", child, "err", err)
		return
	}
	var asked []*pendingRetain
	for _, source := range declared {
		e, ok, err := b.studyEntry(source, parent)
		from := e.From
		if err != nil || !ok {
			from = b.studyStart(child, source)
		}
		asked = append(asked, b.submitRetain(source, child, from))
	}
	for _, r := range asked {
		if _, err := r.await(); err != nil {
			slog.Warn("fork: study index not written", "aria", child, "form", r.source, "err", err)
		}
	}
}

func (b *XwalBackend) releaseStudies(ariaID string) {
	declared, err := b.studiesOfBoundForm(ariaID)
	if err != nil {
		slog.Warn("purge: the studies cannot be read; the next pass takes the entries they left", "aria", ariaID, "err", err)
		return
	}
	for _, source := range declared {
		if err := b.releasePin(source, ariaID, whateverItSays); err != nil {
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
	before := b.doubtsRaised()
	scan := b.scanDeclarations()
	want, unreadable := scan.want, scan.unreadable
	b.warnBlind(unreadable)
	for _, id := range scan.unfinished {
		b.finishFormPassedOver(id)
	}
	var audit StudyIndexAudit
	var failed []string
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
		restored, whole := b.reconcileSource(source, declared, starts, &audit, scan.stopped == nil)
		if !whole {
			failed = append(failed, source)
		}
		if !restored || len(unreadable) > 0 {
			continue
		}
		if err := b.clearUnreadable(source); err != nil {
			slog.Warn("study index: rebuilt from the declarations and still marked unreadable", "form", source, "err", err)
			continue
		}
		audit.Rebuilt++
	}
	if scan.stopped != nil {
		b.doubtStudiersOf(failed...)
		slog.Warn("study index: the bound forms could not be read through, so nothing is settled; the next pass reads them again", "err", scan.stopped)
		return audit
	}
	b.settleDoubts(before, failed)
	return audit
}

func (b *XwalBackend) clearUnreadable(source string) error {
	return b.studierWrite(source, b.unlessUnlinking(source, func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
		why, lost := present.Get(presentUnreadableKey)
		if !lost {
			return form.Patch{}, form.Patch{}, nil
		}
		return form.Patch{}, form.Build(form.Snapshot{}.SetPath(presentUnreadableKey, why), nil, []string{presentUnreadableKey}), nil
	}))
}

func (b *XwalBackend) reconcileSource(source string, declared map[string]string, starts map[string]studyStampsRead, audit *StudyIndexAudit, takesStrays bool) (restored, whole bool) {
	if err := checkIndexIDs(source); err != nil {
		slog.Warn("study index: a source with no node id is skipped", "form", source, "err", err)
		return false, true
	}
	id, live := b.studiedSource(source)
	if !live {
		if len(declared) == 0 {
			b.forgetPresent(source)
		}
		return false, true
	}
	present, err := b.headPresentOf(id)
	if err != nil {
		slog.Warn("study index: unreadable, the floor stays as it was", "form", source, "err", err)
		return false, false
	}
	whole = true
	why, restored := present.Get(presentUnreadableKey)
	if restored {
		slog.Warn("study index: unreadable, rebuilt from the declarations", "form", source, "err", string(why))
	}
	ix, err := studierEntries(present)
	if err != nil {
		slog.Warn("study index: unreadable, the floor stays as it was", "form", source, "err", err)
		return false, false
	}
	held := map[string]bool{}
	for studier, e := range ix.Studiers {
		if checkIndexIDs(studier) != nil {
			continue
		}
		if _, isDeclared := declared[studier]; !isDeclared && !e.Dropped && takesStrays {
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
	for bare, studier := range declared {
		if held[bare] {
			continue
		}
		if err := b.putStudyEntry(source, bare, StudyEntry{From: b.studyStartIn(starts, studier, id)}); err != nil {
			slog.Warn("study index: a declared studier not indexed", "form", source, "aria", studier, "err", err)
			restored = false
			whole = whole && (errors.Is(err, ErrFormSealed) || errors.Is(err, errSourceGone))
			continue
		}
		audit.Added++
	}
	return restored, whole
}

func (b *XwalBackend) forgetPresent(source string) {
	file := &presentFile{path: b.presentPath(strings.TrimPrefix(source, "@"))}
	removed := false
	for _, path := range []string{file.path, file.logPath()} {
		removed = os.Remove(path) == nil || removed
	}
	b.store.unsyncedPresent.forget(file.path)
	if removed {
		_ = syncDir(filepath.Dir(file.path))
	}
}

func (b *XwalBackend) removeStrayEntry(source, studier string) (bool, error) {
	if b.studierDeclares(studier, source) {
		return false, nil
	}
	if err := b.markStudierDropped(source, studier, true); err != nil {
		return false, err
	}
	if b.studierDeclares(studier, source) {
		return false, b.markStudierDropped(source, studier, false)
	}
	if err := b.removeStudyEntry(source, studier, whileDropped); err != nil {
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
	declared, err := form.ReadStudies(snap)
	if err != nil {
		return true
	}
	want := strings.TrimPrefix(source, "@")
	return slices.ContainsFunc(declared, func(s string) bool { return strings.TrimPrefix(s, "@") == want })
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
		name := strings.TrimSuffix(e.Name(), ".log")
		if source, ok := strings.CutSuffix(name, ".json"); ok && !e.IsDir() {
			out = append(out, source)
		} else if name != e.Name() && !e.IsDir() {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
