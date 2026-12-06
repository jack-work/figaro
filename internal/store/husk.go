package store

import "log/slog"

func (b *XwalBackend) keepsAsHusk(id string) bool {
	if !huskKind(b.store.trunks.Kind(id)) {
		return false
	}
	if taken := b.store.tree.DeleteSet(id); len(taken) > 1 {
		return false
	}
	_, studied := b.StudyIndexOf(id).Floor()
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
	for _, id := range ids {
		if meta, err := readJSON[AriaMeta](b.metaPath(id)); err != nil || meta == nil || !meta.Husk {
			continue
		}
		if _, studied := b.StudyIndexOf(id).Floor(); studied {
			continue
		}
		b.dropHandle(id)
		b.forgetReadable(id)
		b.dropForm(id)
		if err := b.store.removeLeaf(id, false, nil, nil, nil, b.unlinked); err != nil {
			slog.Warn("husk: not collected", "form", id, "err", err)
			continue
		}
		collected++
	}
	return collected + b.collectLegacyHusks()
}

func huskKind(kind string, ok bool) bool {
	return ok && (kind == string(kindForm) || kind == string(kindConversation))
}
