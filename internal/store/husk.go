package store

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
)

const blindWarnEvery = 10 * time.Minute

type blindWarning struct {
	forms string
	at    time.Time
}

func (b *XwalBackend) warnBlind(unreadable []string) {
	if len(unreadable) == 0 {
		b.blindWarned.Store(nil)
		return
	}
	slices.Sort(unreadable)
	forms := strings.Join(unreadable, ", ")
	last := b.blindWarned.Load()
	if last != nil && last.forms == forms && time.Since(last.at) < blindWarnEvery {
		return
	}
	if !b.blindWarned.CompareAndSwap(last, &blindWarning{forms: forms, at: time.Now()}) {
		return
	}
	slog.Warn("bound forms cannot be read: their studies are not reconciled until they read again, and a deleted form that only they study goes without telling them",
		"forms", forms)
}

func (b *XwalBackend) CollectHusks() int {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	ids := make([]string, 0, len(b.buried))
	for id := range b.buried {
		ids = append(ids, id)
	}
	b.ttlMu.Unlock()
	b.shiftGoing(ids, 1)
	marked := map[string]bool{}
	for _, id := range ids {
		marked[id] = true
	}
	defer func() {
		var left []string
		for id := range marked {
			left = append(left, id)
		}
		b.shiftGoing(left, -1)
	}()
	collected := 0
	for progress := true; progress; {
		progress = false
		for _, id := range ids {
			if !marked[id] {
				continue
			}
			if b.collectHusk(id) {
				b.shiftGoing([]string{id}, -1)
				delete(marked, id)
				collected++
				progress = true
			}
		}
	}
	return collected + b.collectLegacyHusks()
}

func (b *XwalBackend) collectHusk(id string) bool {
	if _, ok := b.store.trunks.Kind(id); !ok {
		return false
	}
	if meta, err := b.Meta(id); err != nil || meta == nil || !meta.Husk || meta.TombstonedAtMS == 0 {
		return false
	}
	return b.collectUnused(id)
}

func (b *XwalBackend) seenStudied(id string) bool {
	present, err := b.headPresentOf(id)
	return err != nil || studiedIn(present)
}

func (b *XwalBackend) collectUnused(id string) bool {
	if b.seenStudied(id) {
		return false
	}
	bar := &birthBar{store: b.store}
	defer bar.lift()
	decided, err := bar.decide(id, false, nil, b.store.homeAsDrawn)
	if err != nil {
		return false
	}
	if gone, err := b.sealing(id, func(f *Form) (bool, error) {
		if _, err := f.seal("deleted", 0, func(_, present form.Snapshot) (bool, error) { return b.mayBeStudied(id)(present), nil }); err != nil {
			return false, err
		}
		return f.letHuskGo(b.mayBeStudied(id))
	}); err != nil || !gone {
		return false
	}
	b.atRemoveStage(id, "decided")
	b.dropHandle(id)
	b.forgetReadable(id)
	b.dropForm(id)
	if err := b.store.carryOutRemoval(decided, nil, b.unlinked); err != nil {
		slog.Warn("husk: not collected", "form", id, "err", err)
		return false
	}
	return true
}

func huskKind(kind string, ok bool) bool {
	return ok && (kind == string(kindForm) || kind == string(kindConversation))
}

func (b *XwalBackend) markRemoving(id string) []string {
	taken := append(b.store.tree.DeleteSet(id), id)
	b.shiftGoing(taken, 1)
	return taken
}

func (b *XwalBackend) unmarkRemoving(taken []string) {
	b.shiftGoing(taken, -1)
}

func (b *XwalBackend) shiftGoing(ids []string, by int) {
	for {
		old := b.going.Load()
		next := map[string]int{}
		if old != nil {
			for k, v := range *old {
				next[k] = v
			}
		}
		for _, id := range ids {
			if next[id] += by; next[id] <= 0 {
				delete(next, id)
			}
		}
		if b.going.CompareAndSwap(old, &next) {
			if hook := b.goingCleared.Load(); hook != nil && old != nil {
				for _, id := range ids {
					if (*old)[id] > 0 && next[id] == 0 {
						go (*hook)(id)
					}
				}
			}
			return
		}
	}
}

var ErrSourceGoing = errors.New("study: the form is being deleted or moved; retry once it settles")

func (b *XwalBackend) goingNow(id string) bool {
	going := b.going.Load()
	return going != nil && (*going)[id] > 0
}

func (b *XwalBackend) goneOrGoing(id string) bool {
	if isReservedForm(id) {
		return false
	}
	if going := b.going.Load(); going != nil && (*going)[id] > 0 {
		return true
	}
	if _, ok := b.store.trunks.Kind(id); !ok {
		return true
	}
	return b.Buried(id) && !b.IsHusk(id)
}

func (b *XwalBackend) doomed(id string) bool {
	if b.Buried(id) {
		return true
	}
	snap, err := b.peekFormState(id)
	return err == nil && sealedToDelete(snap)
}

func (b *XwalBackend) atRemoveStage(id, stage string) {
	if hook := b.removeStage; hook != nil {
		hook(id, stage)
	}
}

var errStillStudied = errors.New("a studier holds the form")

func (b *XwalBackend) collectUnstudiedAt(id string, version uint64) bool {
	if b.seenStudied(id) {
		return false
	}
	bar := &birthBar{store: b.store}
	defer bar.lift()
	decided, err := bar.decide(id, false, nil, b.store.homeAsDrawn)
	if err != nil {
		return false
	}
	b.atRemoveStage(id, "barred")
	if _, err := b.sealing(id, func(f *Form) (bool, error) {
		return f.seal("deleted", version, func(_, present form.Snapshot) (bool, error) {
			if b.mayBeStudied(id)(present) {
				return false, errStillStudied
			}
			return false, nil
		})
	}); err != nil {
		return false
	}
	b.atRemoveStage(id, "decided")
	b.dropHandle(id)
	b.forgetReadable(id)
	if err := b.store.carryOutRemoval(decided, b.bury, b.unlinked); err != nil {
		slog.Warn("default form: not collected", "form", id, "err", err)
		return false
	}
	return true
}
