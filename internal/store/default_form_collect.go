package store

import "log/slog"

func (b *XwalBackend) CollectSupersededDefaultForms() []string {
	if b.closed.Load() {
		return nil
	}
	records, err := b.supersededDefaultForms()
	if err != nil || len(records) == 0 {
		return nil
	}
	owed := b.studyOwed()
	var collected []string
	for _, rec := range records {
		id := rec.FormID
		n, exists := b.store.Node(id)
		if exists {
			v, err := b.FormVersion(id)
			if err != nil || v != rec.BirthVersion || n.Kind != KindForm || !b.collectUnused(id, owed) {
				continue
			}
			collected = append(collected, id)
		}
		if err := b.forgetDefaultForm(id); err != nil {
			slog.Warn("default form collection records", "form", id, "err", err)
		}
	}
	if len(collected) > 0 {
		slog.Info("collected superseded default forms", "count", len(collected))
	}
	return collected
}
