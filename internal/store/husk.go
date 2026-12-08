package store

import (
	"log/slog"
	"strings"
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

func (b *XwalBackend) studyOwed() func(string) bool {
	var declared map[string][]string
	return func(id string) bool {
		if b.studied(id) {
			return true
		}
		if declared == nil {
			declared = b.studiersBySource()
		}
		return b.repinStudiers(id, "", declared[strings.TrimPrefix(id, "@")])
	}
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
	collected := 0
	owed := b.studyOwed()
	for progress := true; progress; {
		progress = false
		for _, id := range ids {
			if b.collectHusk(id, owed) {
				collected++
				progress = true
			}
		}
	}
	return collected + b.collectLegacyHusks()
}

func (b *XwalBackend) collectHusk(id string, owed func(string) bool) bool {
	if meta, err := b.Meta(id); err != nil || meta == nil || !meta.Husk || meta.TombstonedAtMS == 0 {
		return false
	}
	return b.collectUnused(id, owed)
}

func (b *XwalBackend) collectUnused(id string, owed func(string) bool) bool {
	if owed(id) || len(b.store.tree.DeleteSet(id)) > 1 {
		return false
	}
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
