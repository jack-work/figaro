package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/progress"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
)

func (b *XwalBackend) materializeLegacyUI() (LibrettosOut, error) {
	var ids []string
	for _, t := range b.store.trunks.ListLight() {
		if t.Kind == string(kindConversation) {
			ids = append(ids, t.ID)
		}
	}
	rep, err := foldEach(ids, foldWorkers(), func(id string) (LibrettosOut, error) {
		b.foldReached("materialize:" + id)
		rep, err := b.materializeLegacyAria(id)
		return rep, passOver("legacy study rows", id, err)
	})
	b.closeLegacyReaders()
	return rep, err
}

func foldWorkers() int { return min(runtime.GOMAXPROCS(0), 8) }

func foldEach(ids []string, workers int, fold func(id string) (LibrettosOut, error)) (LibrettosOut, error) {
	type folded struct {
		rep LibrettosOut
		err error
	}
	jobs := make(chan string)
	results := make(chan folded, len(ids))
	var failed atomic.Bool
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if failed.Load() {
					continue
				}
				rep, err := fold(id)
				if err != nil {
					failed.Store(true)
				}
				results <- folded{rep, err}
			}
		}()
	}
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)
	wg.Wait()
	close(results)
	var total LibrettosOut
	var first error
	for r := range results {
		total.Materialized += r.rep.Materialized
		total.Swept += r.rep.Swept
		total.StampsDropped += r.rep.StampsDropped
		if first == nil {
			first = r.err
		}
	}
	return total, first
}

type legacyRecord struct {
	lt      uint64
	role    message.Role
	form    uint64
	stamped map[string]uint64
	ended   string
}

func (b *XwalBackend) materializeLegacyAria(id string) (LibrettosOut, error) {
	var records []legacyRecord
	unread := b.rawIR(id, collectLegacyRecords(&records))
	return b.materializeReadRecords(id, records, unread)
}

func (b *XwalBackend) materializeReadRecords(id string, records []legacyRecord, unread error) (LibrettosOut, error) {
	rep, err := b.materializeLegacyRecords(id, records)
	return rep, errors.Join(err, unread)
}

func collectLegacyRecords(records *[]legacyRecord) func(uint64, message.Role, string, map[string]uint64) bool {
	return func(lt uint64, role message.Role, ended string, cursors map[string]uint64) bool {
		r := legacyRecord{lt: lt, role: role, form: cursors[chanForm], ended: ended}
		for k, v := range cursors {
			if source, ok := strings.CutPrefix(k, legacyCursorPrefix); ok {
				if r.stamped == nil {
					r.stamped = map[string]uint64{}
				}
				r.stamped[source] = v
			}
		}
		*records = append(*records, r)
		return true
	}
}

func (b *XwalBackend) materializeLegacyRecords(id string, records []legacyRecord) (LibrettosOut, error) {
	var rep LibrettosOut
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
	var rows []arialog.Entry[[]json.RawMessage]
	last := map[string]uint64{}
	named := map[string]bool{}
	for i, r := range records {
		progress.Bump(1)
		if i > 0 {
			forgetEndedStudy(last, records[i-1].ended)
		}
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
		bound, unbound := b.FormStateAt(id, r.form)
		if unbound != nil {
			unbound = fmt.Errorf("legacy UI %s LT %d: bound form: %w", id, r.lt, unbound)
			if IsTheWholeStores(unbound) {
				return rep, unbound
			}
			if !named[id] {
				named[id] = true
				_ = passOver("legacy study rows", id, unbound)
			}
		}
		deltas := map[string]livedoc.FormDelta{}
		windows := map[string]StudyWindowTold{}
		limits := form.ReadDeltaLimits(bound)
		for source, upTo := range r.stamped {
			after := prev[source]
			if swept[source] || upTo <= after {
				continue
			}
			f, _ := b.legacyHusk(source)
			kind := livedoc.FormStudied
			if f.Read().Snapshot.Has("target-aria") {
				kind = livedoc.FormRole
			}
			resync := livedoc.FormDelta{Kind: kind, Event: livedoc.FormResync, Form: source}
			if unbound != nil {
				deltas[livedoc.ResyncPath(source)] = resync
				continue
			}
			if head := f.Read().Version; upTo > head {
				deltas[livedoc.ResyncPath(source)] = resync
				if upTo = head; upTo <= after {
					continue
				}
			}
			ps, err := legacyWindow(f, after, upTo)
			if err != nil {
				deltas[livedoc.ResyncPath(source)] = resync
				err = fmt.Errorf("legacy UI %s LT %d: libretto %s%s (%d,%d]: %w", id, r.lt, legacyLibrettoPrefix, strings.TrimPrefix(source, "@"), after, upTo, err)
				if named[source] {
					continue
				}
				named[source] = true
				if err := passOver("legacy study rows", source, err); err != nil {
					return rep, err
				}
				continue
			}
			keys := form.StudyKeys(bound, source)
			window := make([]message.Patch, len(ps))
			for i, vp := range ps {
				window[i] = studyPatch(vp.Patch)
			}
			livedoc.FoldStudy(deltas, source, kind, keys, window...)
			w := countLegacyWindow(f, after, upTo, keys, ps)
			w.Limit = limits.TotalBytes
			windows[source] = w
		}
		raw, err := EncodeStudyRow(deltas, windows)
		if err != nil {
			return rep, err
		}
		rows = append(rows, arialog.Entry[[]json.RawMessage]{FigaroLT: r.lt, Payload: []json.RawMessage{raw}})
	}
	if len(rows) == 0 {
		return rep, nil
	}
	if _, err := arialog.AppendBatch(ui, rows); err != nil {
		return rep, fmt.Errorf("legacy UI %s: %d study rows: %w: %w", id, len(rows), errNotWritten, err)
	}
	b.foldReached("row")
	return rep, nil
}

func forgetEndedStudy(last map[string]uint64, ended string) {
	if ended != "" {
		delete(last, ended)
		delete(last, "@"+ended)
	}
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

const legacyCountPage = 64

func countLegacyWindow(f *Form, after, upTo uint64, keys []string, shown []VersionedPatch) StudyWindowTold {
	seen := func(yield func(message.Patch) bool) {
		for _, vp := range shown {
			if !yield(vp.Patch.Without(legacyBookkeeping)) {
				return
			}
		}
	}
	if after > 0 {
		return countChanges(seen, keys, func() (message.Patch, error) {
			before, err := f.StateAt(after)
			if err != nil {
				return message.Patch{}, err
			}
			end := before
			for _, vp := range shown {
				end = end.Apply(vp.Patch)
			}
			return end.Diff(before).Without(legacyBookkeeping), nil
		})
	}
	var unread error
	w := countChanges(func(yield func(message.Patch) bool) {
		for from := uint64(0); from < upTo; from += legacyCountPage {
			page, err := f.PatchesBetween(from, min(from+legacyCountPage, upTo))
			if err != nil {
				unread = err
				return
			}
			for _, vp := range page {
				if !yield(vp.Patch.Without(legacyBookkeeping)) {
					return
				}
			}
		}
	}, keys, func() (message.Patch, error) { return shown[0].Patch.Without(legacyBookkeeping), nil })
	if unread != nil {
		return countChanges(seen, keys, nil)
	}
	return w
}

func legacyBookkeeping(k string) bool { return k == legacyLibrettoAtKey || k == legacyLibrettoRefsKey }

func (b *XwalBackend) closeLegacyReaders() {
	b.modelsMu.Lock()
	defer b.modelsMu.Unlock()
	for _, f := range b.legacy {
		f.Close()
	}
	b.legacy = nil
}
