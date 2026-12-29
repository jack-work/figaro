// Package formdelta derives, per IR record, what changed on the bound form
// and on every studied form.
package formdelta

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	wire "github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/internal/store"
)

type Backend interface {
	FormPatchesBetween(ariaID string, after, upTo uint64) ([]store.VersionedPatch, error)
	Studied(sourceFormID string) (*store.Studied, error)
}

// Seed is the stamps of the record preceding a window. A backward page that
// omits it attributes everything before its first record to that record.
type Seed struct {
	Form    uint64
	Studies map[string]uint64
	Gone    []string
}

func SeedFrom(e arialog.Entry[message.Message]) Seed {
	s := Seed{Form: e.FormChannelVersion, Gone: e.StudyGone}
	if len(e.StudyVersions) > 0 {
		s.Studies = make(map[string]uint64, len(e.StudyVersions))
		for k, v := range e.StudyVersions {
			s.Studies[k] = v
		}
	}
	if fid, ok := StudyEnded(e); ok {
		delete(s.Studies, fid)
	}
	return s
}

func StudyEnded(e arialog.Entry[message.Message]) (string, bool) {
	if mark := e.Payload.Study; mark != nil && !mark.Began {
		return mark.FormID, true
	}
	return "", false
}

// PerRecord returns each record's deltas keyed by LT, then "<formid>.<path>".
func PerRecord(b Backend, ariaID string, entries []arialog.Entry[message.Message]) map[uint64]map[string]livedoc.FormDelta {
	return PerRecordFrom(b, ariaID, Seed{}, entries)
}

type versionSpan struct {
	minAfter uint64
	maxUpTo  uint64
	seen     bool
}

func (s *versionSpan) add(after, upTo uint64) {
	if !s.seen {
		s.minAfter = after
		s.maxUpTo = upTo
		s.seen = true
		return
	}
	if after < s.minAfter {
		s.minAfter = after
	}
	if upTo > s.maxUpTo {
		s.maxUpTo = upTo
	}
}

func scanSpans(seed Seed, entries []arialog.Entry[message.Message]) (versionSpan, map[string]versionSpan) {
	var bound versionSpan
	var studies map[string]versionSpan
	curForm := seed.Form
	curStudy := make(map[string]uint64, len(seed.Studies))
	for k, v := range seed.Studies {
		curStudy[k] = v
	}
	for _, entry := range entries {
		if entry.Payload.Role == message.RoleGenesis {
			curForm = maxU64(curForm, entry.FormChannelVersion)
			for fid, upTo := range entry.StudyVersions {
				curStudy[fid] = maxU64(curStudy[fid], upTo)
			}
			continue
		}
		if entry.FormChannelVersion > curForm {
			bound.add(curForm, entry.FormChannelVersion)
			curForm = entry.FormChannelVersion
		}
		for fid, upTo := range entry.StudyVersions {
			prev := curStudy[fid]
			curStudy[fid] = maxU64(prev, upTo)
			if upTo <= prev {
				continue
			}
			if studies == nil {
				studies = map[string]versionSpan{}
			}
			sp := studies[fid]
			sp.add(prev, upTo)
			studies[fid] = sp
		}
		if fid, ok := StudyEnded(entry); ok {
			delete(curStudy, fid)
		}
	}
	return bound, studies
}

func loadBoundSpan(b Backend, ariaID string, sp versionSpan) ([]store.VersionedPatch, bool) {
	if !sp.seen {
		return nil, true
	}
	ps, err := b.FormPatchesBetween(ariaID, sp.minAfter, sp.maxUpTo)
	return ps, err == nil
}

func PerRecordFrom(b Backend, ariaID string, seed Seed, entries []arialog.Entry[message.Message]) map[uint64]map[string]livedoc.FormDelta {
	out, _, err := assemble(b, ariaID, seed, entries, pass{})
	if err != nil {
		slog.Debug("study rows: incomplete read", "aria", ariaID, "err", err)
	}
	return out
}

func Materialize(b Backend, ariaID string, entries []arialog.Entry[message.Message]) error {
	return heal(b, ariaID, Seed{}, entries)
}

type sealedThrough interface {
	StudySealedThrough(ariaID string) uint64
	MarkStudySealed(ariaID string, lt uint64)
}

type stallCounter interface {
	NoteStudyStall(ariaID string, at uint64) int
}

type rebaseLedger interface {
	StudyRebaseOwed(ariaID, fid string) bool
	MarkStudyRebase(ariaID, fid string, owed bool) error
}

type goneDropper interface {
	DropGoneStudy(ariaID, fid string) error
}

const studyStallBound = 16

type pass struct {
	heals    bool
	giveUpAt uint64
}

func heal(b Backend, ariaID string, seed Seed, entries []arialog.Entry[message.Message]) error {
	_, stopAt, err := assemble(b, ariaID, seed, entries, pass{heals: true})
	if err == nil || stopAt == 0 {
		return err
	}
	stalls, ok := b.(stallCounter)
	if !ok || stalls.NoteStudyStall(ariaID, stopAt) < studyStallBound {
		return err
	}
	slog.Warn("study rows: a window unreadable too long is marked resync", "aria", ariaID, "lt", stopAt, "err", err)
	_, _, err = assemble(b, ariaID, seed, entries, pass{heals: true, giveUpAt: stopAt})
	return err
}

func RecordDelivered(b Backend, ariaID string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
	if len(e.StudyVersions) == 0 && len(e.StudyGone) == 0 {
		return nil
	}
	from := e.LT
	sealed, memo := b.(sealedThrough)
	if memo {
		from = min(from, sealed.StudySealedThrough(ariaID)+1)
	}
	seed := Seed{}
	if prev, _ := log.ReadPage(0, from, 1); len(prev) > 0 {
		seed = SeedFrom(prev[len(prev)-1])
	}
	entries, _ := log.ReadPage(from, e.LT+1, int(e.LT-from+1))
	if len(entries) == 0 || entries[len(entries)-1].LT != e.LT {
		entries = append(entries, e)
	}
	if err := heal(b, ariaID, seed, entries); err != nil {
		return err
	}
	if memo {
		sealed.MarkStudySealed(ariaID, e.LT)
	}
	return nil
}

func assemble(b Backend, ariaID string, seed Seed, entries []arialog.Entry[message.Message], run pass) (map[uint64]map[string]livedoc.FormDelta, uint64, error) {
	if b == nil || ariaID == "" || len(entries) == 0 {
		return nil, 0, nil
	}
	heals := run.heals
	ledger, _ := b.(rebaseLedger)
	var foldErr error
	var stopAt uint64
	stopRows := false
	boundSpan, studySpans := scanSpans(seed, entries)
	boundPatches, boundComplete := loadBoundSpan(b, ariaID, boundSpan)

	out := map[uint64]map[string]livedoc.FormDelta{}
	lastForm := seed.Form
	lastStudy := make(map[string]uint64, len(seed.Studies))
	for k, v := range seed.Studies {
		lastStudy[k] = v
	}
	studied := map[string]*studiedForm{}
	observer := observerState{b: b, id: ariaID}
	wasGone := map[string]bool{}
	for _, fid := range seed.Gone {
		wasGone[fid] = true
	}
	dropper, _ := b.(goneDropper)

	rows := openStudyRows(b, ariaID, entries)
	owedRebase := map[string]bool{}
	owes := func(fid string) bool {
		v, ok := owedRebase[fid]
		if !ok {
			v = ledger != nil && ledger.StudyRebaseOwed(ariaID, fid)
			owedRebase[fid] = v
		}
		return v
	}
	markRebase := func(fid string, owed bool) error {
		owedRebase[fid] = owed
		return ledger.MarkStudyRebase(ariaID, fid, owed)
	}
	for _, entry := range entries {
		if entry.Payload.Role == message.RoleGenesis {
			lastForm = maxU64(lastForm, entry.FormChannelVersion)
			for fid, upTo := range entry.StudyVersions {
				lastStudy[fid] = maxU64(lastStudy[fid], upTo)
			}
			continue
		}

		var deltas map[string]livedoc.FormDelta

		if entry.FormChannelVersion > lastForm {
			var ps []store.VersionedPatch
			if boundComplete {
				ps = store.SlicePatches(boundPatches, lastForm, entry.FormChannelVersion)
			} else {
				ps = boundBetween(b, ariaID, lastForm, entry.FormChannelVersion)
			}
			if len(ps) > 0 && deltas == nil {
				deltas = map[string]livedoc.FormDelta{}
			}
			for _, vp := range ps {
				foldPatch(deltas, ariaID, livedoc.FormBound, vp.Patch)
				observer.advance(vp.Patch)
			}
			lastForm = entry.FormChannelVersion
		}

		if len(entry.StudyVersions) > 0 || len(entry.StudyGone) > 0 {
			if cached, ok := rows.get(entry.LT); ok {
				for fid, upTo := range entry.StudyVersions {
					lastStudy[fid] = maxU64(lastStudy[fid], upTo)
				}
				if len(cached) > 0 {
					deltas = merge(deltas, cached)
				}
				if len(deltas) > 0 {
					out[entry.LT] = deltas
				}
				wasGone = map[string]bool{}
				for _, fid := range entry.StudyGone {
					wasGone[fid] = true
				}
				if fid, ok := StudyEnded(entry); ok {
					delete(lastStudy, fid)
				}
				continue
			}
		}
		advanced, readable := advances(entry, lastStudy), true
		var sd map[string]livedoc.FormDelta
		var resynced, lost, rebased, died map[string]bool
		compacted := map[string]int{}
		windows := map[string]store.StudyWindowTold{}
		giveUp := heals && run.giveUpAt == entry.LT
		before := wasGone
		nowGone := map[string]bool{}
		for _, fid := range entry.StudyGone {
			nowGone[fid] = true
			if wasGone[fid] {
				continue
			}
			delete(lastStudy, fid)
			if studied[fid] == nil {
				studied[fid] = &studiedForm{gone: true}
			}
			resynced = withForm(resynced, fid)
			died = withForm(died, fid)
			advanced = true
		}
		wasGone = nowGone
		for fid, upTo := range entry.StudyVersions {
			prev := lastStudy[fid]
			lastStudy[fid] = maxU64(prev, upTo)
			quiet := upTo <= prev
			if quiet && !(heals && owes(fid)) {
				continue
			}
			sf := studied[fid]
			if sf == nil {
				sf = openStudied(b, fid, studySpans[fid])
				studied[fid] = sf
			}
			if quiet {
				if sf.src == nil {
					continue
				}
				upTo = prev
			}
			owesRebase := owes(fid)
			if sf.src == nil {
				if sf.gone {
					resynced = withForm(resynced, fid)
					died = withForm(died, fid)
					continue
				}
				if giveUp || (heals && owesRebase) {
					resynced = withForm(resynced, fid)
					lost = withForm(lost, fid)
					continue
				}
				readable = false
				foldErr = errors.Join(foldErr, fmt.Errorf("study %s: source unavailable", fid))
				continue
			}
			keys := observer.keysAt(entry.FormChannelVersion, fid)
			var ps []store.VersionedPatch
			if owesRebase {
				var ok bool
				if ps, ok = rebaselined(b, ariaID, fid, sf.src, entry.LT, upTo); ok {
					resynced = withForm(resynced, fid)
					rebased = withForm(rebased, fid)
				} else if giveUp || heals {
					resynced = withForm(resynced, fid)
					lost = withForm(lost, fid)
				} else {
					readable = false
				}
			} else if sf.complete {
				ps = store.SlicePatches(sf.patches, prev, upTo)
			} else {
				var ok bool
				var gone bool
				ps, gone, ok = studiedBetween(sf.src, prev, upTo)
				if gone {
					compacted[fid] = int(upTo - prev)
					slog.Info("study rows: a window lies in compacted history, the net difference is shown", "aria", ariaID, "form", fid, "after", prev, "up_to", upTo)
				}
				if ok && gone {
					resynced = withForm(resynced, fid)
				}
				if !ok {
					ps, ok = rebaselined(b, ariaID, fid, sf.src, entry.LT, upTo)
					if ok || sf.src.Cut(upTo) {
						resynced = withForm(resynced, fid)
						ok = true
					}
				}
				if !ok && giveUp {
					resynced = withForm(resynced, fid)
					lost = withForm(lost, fid)
					ok = true
				}
				if !ok {
					readable = false
					foldErr = errors.Join(foldErr, fmt.Errorf("study %s: window (%d,%d] unavailable", fid, prev, upTo))
				}
			}
			if len(ps) > 0 && sd == nil {
				sd = map[string]livedoc.FormDelta{}
			}
			foldStudied(sd, fid, sf, keys, ps)
			if heals && len(ps) > 0 {
				windows[fid] = store.CountStudyChanges(ps, keys, func() (form.Snapshot, error) {
					if prev == 0 {
						return form.Snapshot{}, nil
					}
					return sf.src.StateAt(prev)
				})
			}
		}

		if len(rebased) > 0 {
			advanced = true
		}
		for fid := range resynced {
			if sd == nil {
				sd = map[string]livedoc.FormDelta{}
			}
			sd[livedoc.ResyncPath(fid)] = livedoc.FormDelta{Kind: studied[fid].kind(), Event: livedoc.FormResync, Form: fid, Count: compacted[fid]}
		}
		for fid := range died {
			sd[fid] = livedoc.FormDelta{Kind: studied[fid].kind(), Event: livedoc.FormDeleted, Form: fid}
		}
		if advanced && !readable {
			if !stopRows {
				stopAt = entry.LT
			}
			stopRows = true
		}
		if heals && advanced && readable && !stopRows {
			for fid := range lost {
				if ledger == nil {
					break
				}
				if err := markRebase(fid, true); err != nil {
					foldErr = errors.Join(foldErr, err)
				}
			}
			err := rows.put(entry.LT, sd, windows, observer.limitsAt(entry.FormChannelVersion))
			switch {
			case errors.Is(err, store.ErrStudyRowBehind):
				slog.Warn("study rows: a record stays without its row, a later one has its own", "aria", ariaID, "lt", entry.LT)
			case err != nil:
				foldErr = errors.Join(foldErr, err)
				stopRows = true
			default:
				for fid := range rebased {
					if err := markRebase(fid, false); err != nil {
						foldErr = errors.Join(foldErr, err)
					}
				}
				for fid := range nowGone {
					before[fid] = true
				}
			}
		}
		if heals && dropper != nil && !stopRows {
			for fid := range nowGone {
				if !before[fid] {
					continue
				}
				if err := dropper.DropGoneStudy(ariaID, fid); err != nil {
					foldErr = errors.Join(foldErr, err)
				}
			}
		}
		if len(sd) > 0 {
			deltas = merge(deltas, livedoc.BoundStudyDeltas(sd, observer.limitsAt(entry.FormChannelVersion)))
		}
		if fid, ok := StudyEnded(entry); ok {
			delete(lastStudy, fid)
		}

		if len(deltas) > 0 {
			out[entry.LT] = deltas
		}
	}
	if len(out) == 0 {
		return nil, stopAt, foldErr
	}
	return out, stopAt, foldErr
}

func advances(entry arialog.Entry[message.Message], last map[string]uint64) bool {
	for fid, upTo := range entry.StudyVersions {
		if upTo > last[fid] {
			return true
		}
	}
	return false
}

func boundBetween(b Backend, ariaID string, after, upTo uint64) []store.VersionedPatch {
	ps, err := b.FormPatchesBetween(ariaID, after, upTo)
	if err == nil {
		return ps
	}
	at, ok := b.(formStateAt)
	if !ok {
		return nil
	}
	ps, _ = diffBetween(func(v uint64) (form.Snapshot, error) { return at.FormStateAt(ariaID, v) }, after, upTo)
	return ps
}

func studiedBetween(src *store.Studied, after, upTo uint64) (ps []store.VersionedPatch, gone, ok bool) {
	ps, err := src.PatchesBetween(after, upTo)
	if err == nil {
		return ps, false, true
	}
	ps, ok = diffBetween(src.StateAt, after, upTo)
	return ps, errors.Is(err, store.ErrBelowFloor), ok
}

func diffBetween(stateAt func(uint64) (form.Snapshot, error), after, upTo uint64) ([]store.VersionedPatch, bool) {
	to, err := stateAt(upTo)
	if err != nil {
		return nil, false
	}
	from := form.Snapshot{}
	if after > 0 {
		if from, err = stateAt(after); err != nil {
			return nil, false
		}
	}
	if p := to.Diff(from); !p.IsIdentity() {
		return []store.VersionedPatch{{Version: upTo, Patch: p}}, true
	}
	return nil, true
}

// studiedPreloadPatches bounds what one assembly holds of a studied form's
// history at once; a longer span is read window by window.
var studiedPreloadPatches uint64 = 2048

type studiedForm struct {
	src      *store.Studied
	gone     bool
	role     bool
	patches  []store.VersionedPatch
	complete bool
}

func openStudied(b Backend, fid string, sp versionSpan) *studiedForm {
	src, err := b.Studied(fid)
	if err != nil || src == nil {
		return &studiedForm{gone: store.FormGone(err)}
	}
	sf := &studiedForm{src: src, complete: true}
	if _, ok := src.State().Get("target-aria"); ok {
		sf.role = true
	}
	if sp.seen && sp.maxUpTo-sp.minAfter <= studiedPreloadPatches {
		ps, err := src.PatchesBetween(sp.minAfter, sp.maxUpTo)
		sf.patches, sf.complete = ps, err == nil
	} else if sp.seen {
		sf.complete = false
	}
	return sf
}

func foldPatch(deltas map[string]livedoc.FormDelta, formID string, kind livedoc.FormKind, p message.Patch) {
	for _, ent := range p.Entries() {
		k, v := ent.Key, ent.New
		if ent.IsRemoval() {
			continue
		}
		put(deltas, formID+"."+k, livedoc.FormDelta{
			Value: v, Prev: ent.Old, Kind: kind, Event: livedoc.FormSet, Form: formID,
		})
	}
	for _, ent := range p.Entries() {
		if !ent.IsRemoval() {
			continue
		}
		k := ent.Key
		put(deltas, formID+"."+k, livedoc.FormDelta{
			Prev: ent.Old, Kind: kind, Event: livedoc.FormRemoved, Form: formID,
		})
	}
}

func foldStudied(deltas map[string]livedoc.FormDelta, fid string, sf *studiedForm, keys []string, ps []store.VersionedPatch) {
	kind := livedoc.FormStudied
	if sf.role {
		kind = livedoc.FormRole
	}
	window := make([]message.Patch, len(ps))
	for i, vp := range ps {
		window[i] = vp.Patch
	}
	livedoc.FoldStudy(deltas, fid, kind, keys, window...)
}

func maxU64(a, b uint64) uint64 {
	if b > a {
		return b
	}
	return a
}

// Attach folds per-record deltas onto the node projected from the record
// carrying the stamp; a record that projects no node attaches to the turn.
func Attach(turns []aria.Turn, deltas map[uint64]map[string]livedoc.FormDelta) {
	if len(deltas) == 0 || len(turns) == 0 {
		return
	}
	lts := orderedLTs(deltas)
	for ti := range turns {
		t := &turns[ti]
		if len(t.LTs) < 2 || t.LTs[1] < t.LTs[0] {
			continue
		}
		start, _ := slices.BinarySearch(lts, t.LTs[0])
		if start >= len(lts) || lts[start] > t.LTs[1] {
			continue
		}
		// First node to claim an LT wins: one record's state renders once.
		claimed := map[uint64]int{}
		var lastClaimed uint64
		for ni := range t.Nodes {
			for _, src := range t.Nodes[ni].Src {
				if _, ok := claimed[src.LT]; !ok {
					claimed[src.LT] = ni
					lastClaimed = maxU64(lastClaimed, src.LT)
				}
			}
		}
		for i := start; i < len(lts) && lts[i] <= t.LTs[1]; i++ {
			lt := lts[i]
			d := deltas[lt]
			if len(d) == 0 {
				continue
			}
			if ni, ok := claimed[lt]; ok {
				t.Nodes[ni].FormDeltas = merge(t.Nodes[ni].FormDeltas, d)
				continue
			}
			// A record that projects no node and trails every node of this
			// turn (a fork's birth record) belongs to the turn after it; with
			// no turn after it, it waits for the composition that has one
			// (Agent.stampSealDeltas on the live path).
			if lt > t.LTs[0] && lt > lastClaimed {
				if ti+1 < len(turns) {
					turns[ti+1].FormDeltas = merge(turns[ti+1].FormDeltas, d)
				}
				continue
			}
			t.FormDeltas = merge(t.FormDeltas, d)
		}
	}
	for i := range turns {
		if parent := wire.ForkedFromOf(turns[i].FormDeltas); parent != "" {
			turns[i].ForkedFrom = parent
		}
	}
}

// AttachOne is Attach for one turn, without the seam rule.
func AttachOne(t *aria.Turn, deltas map[uint64]map[string]livedoc.FormDelta) {
	if t == nil || len(deltas) == 0 {
		return
	}
	claimed := map[uint64]int{}
	for ni := range t.Nodes {
		for _, src := range t.Nodes[ni].Src {
			if _, ok := claimed[src.LT]; !ok {
				claimed[src.LT] = ni
			}
		}
	}
	for _, lt := range orderedLTs(deltas) {
		d := deltas[lt]
		if ni, ok := claimed[lt]; ok {
			t.Nodes[ni].FormDeltas = merge(t.Nodes[ni].FormDeltas, d)
			continue
		}
		t.FormDeltas = merge(t.FormDeltas, d)
	}
	if parent := wire.ForkedFromOf(t.FormDeltas); parent != "" {
		t.ForkedFrom = parent
	}
}

// The fold collapses, so the walk is never map order.
func orderedLTs(deltas map[uint64]map[string]livedoc.FormDelta) []uint64 {
	lts := make([]uint64, 0, len(deltas))
	for lt := range deltas {
		lts = append(lts, lt)
	}
	slices.Sort(lts)
	return lts
}

// merge: a key touched twice in one window renders as first Prev to last
// Value.
func merge(into, from map[string]livedoc.FormDelta) map[string]livedoc.FormDelta {
	if into == nil {
		into = make(map[string]livedoc.FormDelta, len(from))
	}
	hidden := hiddenAfter(into, from)
	for k, v := range from {
		put(into, k, v)
	}
	for fid, cut := range hidden {
		line := fid + livedoc.ElidedSuffix
		if len(cut) == 0 {
			delete(into, line)
			continue
		}
		into[line] = livedoc.Elided(fid, into[line].Kind, slices.Sorted(maps.Keys(cut)))
	}
	return into
}

func hiddenAfter(into, from map[string]livedoc.FormDelta) map[string]map[string]bool {
	earlier, hidden := namesCut(into), namesCut(from)
	if len(earlier) == 0 && len(hidden) == 0 {
		return nil
	}
	for path, d := range into {
		key, ok := strings.CutPrefix(path, d.Form+".")
		if _, again := from[path]; !ok || again || d.Event == livedoc.FormElided || d.Event == livedoc.FormResync {
			continue
		}
		if names := hidden[d.Form]; names[key] || livedoc.UnderAny(key, names) {
			delete(into, path)
		}
	}
	for fid, names := range earlier {
		later := maps.Clone(hidden[fid])
		if later == nil {
			later = map[string]bool{}
			hidden[fid] = map[string]bool{}
		}
		for path, d := range from {
			if key, ok := strings.CutPrefix(path, fid+"."); ok && d.Form == fid && d.Event != livedoc.FormElided && d.Event != livedoc.FormResync {
				later[key] = true
			}
		}
		for key := range names {
			if !later[key] && !livedoc.UnderAny(key, later) {
				hidden[fid][key] = true
			}
		}
	}
	return hidden
}

func namesCut(deltas map[string]livedoc.FormDelta) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, d := range deltas {
		if len(d.Cut) == 0 {
			continue
		}
		out[d.Form] = map[string]bool{}
		for _, key := range d.Cut {
			out[d.Form][key] = true
		}
	}
	return out
}

func put(deltas map[string]livedoc.FormDelta, key string, d livedoc.FormDelta) {
	if prior, ok := deltas[key]; ok {
		d.Prev = prior.Prev
	}
	deltas[key] = d
}

type formStateAt interface {
	FormStateAt(ariaID string, version uint64) (form.Snapshot, error)
}

// observerState is the observer's bound form as of the record being folded,
// read once and advanced by the patches the loop already holds.
type observerState struct {
	b      Backend
	id     string
	snap   form.Snapshot
	loaded bool
}

func (o *observerState) advance(p message.Patch) {
	if o.loaded {
		o.snap = o.snap.Apply(p)
	}
}

func (o *observerState) limitsAt(version uint64) form.DeltaLimits {
	o.load(version)
	return form.ReadDeltaLimits(o.snap)
}

func (o *observerState) keysAt(version uint64, fid string) []string {
	if !o.load(version) {
		return nil
	}
	return form.StudyKeys(o.snap, fid)
}

func (o *observerState) load(version uint64) bool {
	if !o.loaded {
		at, ok := o.b.(formStateAt)
		if !ok {
			return false
		}
		snap, err := at.FormStateAt(o.id, version)
		if err != nil {
			return false
		}
		o.snap, o.loaded = snap, true
	}
	return true
}

type studyRows struct {
	b    studyRowsBackend
	aria string
	byLT map[uint64][]json.RawMessage
}

type studyRowsBackend interface {
	OpenStudyDeltas(ariaID string) (arialog.Log[[]json.RawMessage], error)
	PutStudyRow(ariaID string, lt uint64, row json.RawMessage) error
}

func openStudyRows(b Backend, ariaID string, entries []arialog.Entry[message.Message]) studyRows {
	sb, ok := b.(studyRowsBackend)
	if !ok || len(entries) == 0 {
		return studyRows{}
	}
	log, err := sb.OpenStudyDeltas(ariaID)
	if err != nil {
		return studyRows{}
	}
	first, last := entries[0].LT, entries[len(entries)-1].LT
	r := studyRows{b: sb, aria: ariaID, byLT: map[uint64][]json.RawMessage{}}
	for _, e := range store.StudyRowsBetween(log, first-1, last) {
		if e.FigaroLT >= first && e.FigaroLT <= last {
			r.byLT[e.FigaroLT] = e.Payload
		}
	}
	return r
}

func (r studyRows) get(lt uint64) (map[string]livedoc.FormDelta, bool) {
	payload, ok := r.byLT[lt]
	if !ok || len(payload) != 1 {
		return nil, false
	}
	row, err := store.DecodeStudyRow(payload[0])
	if err != nil {
		return nil, false
	}
	return row.Shown(), true
}

func (r studyRows) put(lt uint64, d map[string]livedoc.FormDelta, windows map[string]store.StudyWindowTold, limits form.DeltaLimits) error {
	if r.b == nil {
		return nil
	}
	for fid, w := range windows {
		w.Limit = limits.TotalBytes
		windows[fid] = w
	}
	raw, err := store.EncodeStudyRow(d, windows)
	if err != nil {
		return err
	}
	return r.b.PutStudyRow(r.aria, lt, raw)
}

func withForm(set map[string]bool, fid string) map[string]bool {
	if set == nil {
		set = map[string]bool{}
	}
	set[fid] = true
	return set
}

func (sf *studiedForm) kind() livedoc.FormKind {
	if sf.role {
		return livedoc.FormRole
	}
	return livedoc.FormStudied
}

func rebaselined(b Backend, ariaID, fid string, src *store.Studied, beforeLT, upTo uint64) ([]store.VersionedPatch, bool) {
	view, ok := deliveredView(b, ariaID, fid, beforeLT)
	if !ok {
		return nil, false
	}
	to, err := src.StateAt(upTo)
	if err != nil {
		return nil, false
	}
	if p := to.Diff(view); !p.IsIdentity() {
		return []store.VersionedPatch{{Version: upTo, Patch: p}}, true
	}
	return nil, true
}

func deliveredView(b Backend, ariaID, fid string, beforeLT uint64) (form.Snapshot, bool) {
	sb, ok := b.(studyRowsBackend)
	if !ok || beforeLT == 0 {
		return form.Snapshot{}, false
	}
	log, err := sb.OpenStudyDeltas(ariaID)
	if err != nil {
		return form.Snapshot{}, false
	}
	view := form.Snapshot{}
	for _, row := range store.StudyRowsBetween(log, 0, beforeLT-1) {
		if len(row.Payload) != 1 {
			continue
		}
		told, err := store.DecodeStudyRow(row.Payload[0])
		if err != nil {
			return form.Snapshot{}, false
		}
		for _, path := range livedoc.ParentsFirst(told.Deltas, fid) {
			d := told.Deltas[path]
			if d.Superseded {
				continue
			}
			key := strings.TrimPrefix(path, fid+".")
			switch d.Event {
			case livedoc.FormSet, "":
				view = view.SetPath(key, d.Value)
			case livedoc.FormRemoved:
				view = view.DeletePath(key)
			}
		}
	}
	return view, true
}

type MoveTeller interface {
	Backend
	StudiersOfEach(ids []string) map[string][]string
	MarkMovedAway(id, dest string) (uint64, error)
	ObserveForAppend(aria, formID string) (undo func())
	OpenFigIR(aria string) (arialog.Log[message.Message], error)
	EndStudy(aria, formID string) error
}

func TellMovedAway(b MoveTeller, id, dest string) error {
	_, err := TellAllMovedAway(b, nil, []string{id}, dest)
	return err
}

type ResidentTeller interface {
	TellResident(aria, id string) (handled bool, err error)
}

func TellAllMovedAway(b MoveTeller, resident ResidentTeller, ids []string, dest string) (map[string][]string, error) {
	var errs error
	told := b.StudiersOfEach(ids)
	for id, studiers := range told {
		errs = errors.Join(errs, tellMovedAway(b, resident, id, dest, studiers))
	}
	return told, errs
}

func tellMovedAway(b MoveTeller, resident ResidentTeller, id, dest string, studiers []string) error {
	if len(studiers) == 0 {
		return nil
	}
	death, err := b.MarkMovedAway(id, dest)
	if err != nil {
		return fmt.Errorf("move %s: the death of its study: %w", id, err)
	}
	var errs error
	for _, s := range studiers {
		if resident != nil {
			if handled, err := resident.TellResident(s, id); handled {
				if err != nil {
					errs = errors.Join(errs, fmt.Errorf("move %s: telling %s: %w", id, s, err))
				}
				continue
			}
		}
		if err := tellOneMovedAway(b, s, id, death); err != nil {
			errs = errors.Join(errs, fmt.Errorf("move %s: telling %s: %w", id, s, err))
		}
	}
	return errs
}

func tellOneMovedAway(b MoveTeller, aria, id string, death uint64) error {
	log, err := b.OpenFigIR(aria)
	if err != nil {
		return err
	}
	if told, ok := toldOfDeath(log, id, death); ok {
		if err := RecordDelivered(b, aria, log, told); err != nil {
			return err
		}
		return b.EndStudy(aria, id)
	}
	undo := b.ObserveForAppend(aria, id)
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role:      message.RoleInput,
		Study:     &message.StudyMark{FormID: id},
		Timestamp: time.Now().UnixMilli(),
	}})
	undo()
	if err != nil {
		return err
	}
	if err := RecordDelivered(b, aria, log, e); err != nil {
		return err
	}
	return b.EndStudy(aria, id)
}

func toldOfDeath(log arialog.Log[message.Message], id string, death uint64) (arialog.Entry[message.Message], bool) {
	es := log.Read()
	for i := len(es) - 1; i >= 0; i-- {
		e := es[i]
		if mark := e.Payload.Study; mark != nil && mark.FormID == id {
			return e, !mark.Began && e.StudyVersions[id] >= death
		}
		if v, ok := e.StudyVersions[id]; ok && v < death {
			break
		}
	}
	return arialog.Entry[message.Message]{}, false
}
