package store

import (
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/topo"
)

const blindWarnEvery = 10 * time.Minute

type sealsFound struct {
	sealed []string
	unread map[string]error
}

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
	b.buryWhatAStopLeftSealed()
	dead := b.deadToCollect()
	b.shiftGoing(dead, 1)
	defer b.shiftGoing(dead, -1)
	return b.unlinkDead(b.letGoLeavesFirst(dead)) + b.collectLegacyHusks()
}

func (b *XwalBackend) buryWhatAStopLeftSealed() {
	found := b.sealedAtScan.Load()
	if found == nil {
		return
	}
	unread := maps.Clone(found.unread)
	left := slices.DeleteFunc(slices.Clone(found.sealed), func(id string) bool {
		snap, err := b.peekFormState(id)
		if err != nil {
			unread[id] = err
		}
		return err != nil || !sealedToDelete(snap) || b.goingNow(id) || b.Buried(id) || b.departing(id)
	})
	if len(left) == 0 {
		return
	}
	b.shiftGoing(left, 1)
	defer b.shiftGoing(left, -1)
	defer b.store.trunks.BarBirths(left)()
	b.warnHeld(b.burySealed(left, unread).held, unread)
}

func (b *XwalBackend) warnHeld(held []string, unread map[string]error) {
	if len(held) == 0 {
		b.heldWarned.Store(nil)
		return
	}
	slices.Sort(held)
	why := make([]string, 0, len(held))
	for _, id := range held {
		why = append(why, fmt.Sprintf("%s: %v", id, unread[id]))
	}
	said := strings.Join(why, "; ")
	if last := b.heldWarned.Load(); last != nil && *last == said {
		return
	}
	b.heldWarned.Store(&said)
	slog.Warn("a deleted figaro stays until those whose history runs through it can be read", "unread", said)
}

func (b *XwalBackend) burySealed(ids []string, unread map[string]error) removal {
	b.store.deleting.Lock()
	ids = b.store.stillHere(ids)
	b.store.trunks.BarUntilUnlinked(ids)
	b.store.deleting.Unlock()
	r := b.cutSurvivorsFree(slices.DeleteFunc(ids, b.Buried), func(survivor string) fate {
		switch {
		case b.Buried(survivor):
			return passedOver
		case unread[survivor] != nil:
			return heldUntilRead
		}
		return cutFree
	})
	bound := b.store.stillInherited(r)
	for _, id := range r.taken {
		if !bound[id] {
			b.hideSealed(id)
		}
		b.atRemoveStage(id, "hidden")
	}
	return r
}

func (b *XwalBackend) hideSealed(id string) {
	b.store.deleting.Lock()
	defer b.store.deleting.Unlock()
	if len(b.store.stillHere([]string{id})) > 0 && !b.Buried(id) {
		b.buryAsHusk(id)
	}
}

func (b *XwalBackend) cutSurvivorsFree(dead []string, fateOf func(survivor string) fate) removal {
	b.store.deleting.Lock()
	r := b.store.placeSurvivors(dead, fateOf)
	b.store.deleting.Unlock()
	b.store.cutFreeWhoCanBe(r, b.takesNobody)
	return r
}

func (b *XwalBackend) departing(id string) bool {
	_, departing := b.moves.Tombstone(id)
	return departing
}

func (b *XwalBackend) deadToCollect() []string {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	ids := make([]string, 0, len(b.buried))
	for id := range b.buried {
		ids = append(ids, id)
	}
	b.ttlMu.Unlock()
	return slices.DeleteFunc(b.store.stillHere(ids), func(id string) bool {
		if b.goingNow(id) || b.departing(id) {
			return true
		}
		if b.IsHusk(id) {
			return false
		}
		snap, err := b.FormState(id)
		if err != nil {
			return IsTheWholeStores(err)
		}
		return sealedBecause(snap) == movedAway
	})
}

func (b *XwalBackend) letGoLeavesFirst(dead []string) []string {
	edges, at := b.store.tree.Edges(), b.store.TopologyAdjacency()
	below := topo.ChildIndex(at, func(id string) (string, bool) {
		if up, drawn := edges[id]; drawn {
			return up, true
		}
		return at.From(id)
	})
	isDead := make(map[string]bool, len(dead))
	for _, id := range dead {
		isDead[id] = true
	}
	let := map[string]bool{}
	var gone []string
	var walk func(id string) bool
	walk = func(id string) bool {
		if done, seen := let[id]; seen || !isDead[id] {
			return done
		}
		let[id] = false
		bare := true
		for _, child := range below[id] {
			bare = walk(child) && bare
		}
		if bare && b.letGo(id) {
			let[id] = true
			gone = append(gone, id)
		}
		return let[id]
	}
	for _, id := range dead {
		walk(id)
	}
	return gone
}

func (b *XwalBackend) letGo(id string) bool {
	gone, err := b.sealing(id, func(f *Form) (bool, error) {
		if _, err := f.seal(deletedReason, 0, func(_, present form.Snapshot) (bool, error) { return b.mayBeStudied(id)(present), nil }); err != nil {
			return false, err
		}
		return f.letHuskGo(b.mayBeStudied(id))
	})
	if errors.Is(err, errUnreadableForm) {
		gone, err = !b.seenStudied(id), nil
	}
	if err != nil || !gone {
		return false
	}
	b.atRemoveStage(id, "decided")
	return true
}

func (b *XwalBackend) unlinkDead(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	for _, id := range ids {
		b.dropHandle(id)
		b.forgetReadable(id)
		b.dropForm(id)
	}
	r := b.cutSurvivorsFree(ids, everybodyIsCutFree)
	bound := b.store.stillInherited(r)
	collected := 0
	for _, tree := range b.store.storedTrees(ids) {
		if slices.ContainsFunc(tree, func(id string) bool { return bound[id] }) {
			continue
		}
		collected += b.unlinkTree(tree, r.homes)
		b.atRemoveStage(tree[0], "unlinked")
	}
	return collected
}

func (b *XwalBackend) unlinkTree(tree []string, homes map[string]string) int {
	b.store.deleting.Lock()
	defer b.store.deleting.Unlock()
	if slices.ContainsFunc(tree, b.departing) {
		return 0
	}
	b.atRemoveStage(tree[0], "unlinking")
	if err := b.store.unlink(removal{id: tree[0], taken: tree, homes: homes}, nil, b.unlinked); err != nil {
		slog.Warn("husk: not collected", "form", tree[0], "taken", len(tree), "err", err)
		return 0
	}
	return len(tree)
}

func (b *XwalBackend) seenStudied(id string) bool {
	present, err := b.headPresentOf(id)
	return err != nil || b.mayBeStudied(id)(present)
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
	if gone, err := b.store.trunks.Vanished(id); gone || err != nil {
		return gone
	}
	return b.Buried(id) && !b.IsHusk(id)
}

var ErrBeingDeleted = xwal.ErrBeingDeleted

func (b *XwalBackend) BeingDeleted(id string) bool {
	if isReservedForm(id) || !huskKind(b.store.trunks.Kind(id)) {
		return false
	}
	return b.doomed(id) || b.goingNow(id) && !b.departing(id)
}

func (b *XwalBackend) refuseBirthUnderASeal(parent string, inherited form.Snapshot) error {
	if b.Buried(parent) || form.RuntimeHas(inherited, TombstoneKey) {
		return fmt.Errorf("fork: %s %w", parent, ErrBeingDeleted)
	}
	return nil
}

func (b *XwalBackend) refuseChildrenOfTheDoomed(parents iter.Seq[string]) error {
	asked := map[string]bool{}
	for up := range parents {
		if asked[up] {
			continue
		}
		asked[up] = true
		if huskKind(b.store.trunks.Kind(up)) && b.doomed(up) {
			return fmt.Errorf("nothing goes under it: %s %w", up, ErrBeingDeleted)
		}
	}
	return nil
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
	b.shiftGoing([]string{id}, 1)
	defer b.shiftGoing([]string{id}, -1)
	bar := b.birthBar()
	defer bar.lift()
	decided, err := bar.decide(id, false, nil, b.store.homeAsDrawn)
	if err != nil || len(decided.taken) > 1 || len(decided.orphans) > 0 {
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
		b.burySealed([]string{id}, nil)
		return false
	}
	return true
}
