package store

import "log/slog"

func (b *XwalBackend) CollectSupersededDefaultForms() []string {
	b.defaultFormsMu.Lock()
	defer b.defaultFormsMu.Unlock()
	if b.closed.Load() {
		return nil
	}
	records, err := b.supersededDefaultForms()
	if err != nil || len(records) == 0 {
		return nil
	}
	current := ""
	if rec, err := b.LoadDefaultForm(); err != nil {
		return nil
	} else if rec != nil {
		current = rec.FormID
	}
	owed := b.studyOwed()
	var collected []string
	var kept []DefaultFormRecord
	for _, rec := range records {
		id := rec.FormID
		n, exists := b.store.Node(id)
		if !exists {
			continue
		}
		v, err := b.FormVersion(id)
		if id == current || err != nil || v != rec.BirthVersion || n.Kind != KindForm || !b.collectUnused(id, owed) {
			kept = append(kept, rec)
			continue
		}
		collected = append(collected, id)
	}
	if err := b.saveSupersededDefaultForms(kept); err != nil {
		slog.Warn("default form collection records", "err", err)
	}
	if len(collected) > 0 {
		slog.Info("collected superseded default forms", "count", len(collected))
	}
	return collected
}
