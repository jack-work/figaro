package store

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
)

func (b *XwalBackend) huskSet(id string, owed func(string) bool) []string {
	taken := b.store.tree.DeleteSet(id)
	if len(taken) == 0 {
		taken = []string{id}
	}
	for _, t := range taken {
		if !huskKind(b.store.trunks.Kind(t)) {
			continue
		}
		if owed(t) {
			return taken
		}
	}
	return nil
}

type owedCheck struct {
	b        *XwalBackend
	declared map[string][]string
	blind    bool
}

func (c *owedCheck) scan() {
	if c.declared == nil {
		var unreadable []string
		c.declared, unreadable = c.b.studiersBySource()
		c.blind = len(unreadable) > 0
		c.b.warnBlind(unreadable)
	}
}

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
	slog.Warn("bound forms cannot be read: deletes keep husks and the husk collector waits until they read again or are deleted",
		"forms", forms)
}

func (c *owedCheck) owed(id string) bool {
	if c.b.studied(id) {
		return true
	}
	c.scan()
	return c.b.repinStudiers(id, "", c.declared[strings.TrimPrefix(id, "@")]) || c.blind
}

func (b *XwalBackend) studyOwed() func(string) bool {
	c := &owedCheck{b: b}
	return c.owed
}

func (b *XwalBackend) studied(id string) bool {
	ix, err := b.StudyIndexOf(id)
	if err != nil {
		return true
	}
	_, studied := ix.Floor()
	return studied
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
	owed := b.studyOwed()
	for progress := true; progress; {
		progress = false
		for _, id := range ids {
			if !marked[id] {
				continue
			}
			if b.collectHusk(id, owed) {
				b.shiftGoing([]string{id}, -1)
				delete(marked, id)
				collected++
				progress = true
			}
		}
	}
	return collected + b.collectLegacyHusks(owed)
}

func (b *XwalBackend) collectHusk(id string, owed func(string) bool) bool {
	if _, ok := b.store.trunks.Kind(id); !ok {
		return false
	}
	if meta, err := b.Meta(id); err != nil || meta == nil || !meta.Husk || meta.TombstonedAtMS == 0 {
		return false
	}
	return b.collectUnused(id, owed)
}

func (b *XwalBackend) collectUnused(id string, owed func(string) bool) bool {
	if len(b.store.tree.DeleteSet(id)) > 1 || owed(id) {
		return false
	}
	b.atRemoveStage(id, "decided")
	b.dropHandle(id)
	b.forgetReadable(id)
	b.dropForm(id)
	if err := b.store.removeLeaf(id, false, nil, nil, nil, b.unlinked); err != nil {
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

func (b *XwalBackend) atRemoveStage(id, stage string) {
	if hook := b.removeStage; hook != nil {
		hook(id, stage)
	}
}
