package angelus

import (
	"context"
	"log/slog"
)

const wokeByRestart = "restart"

func (a *Angelus) vanished(id string) (bool, error) {
	if _, ok := a.Backend.NodeLink(id); ok {
		return false, nil
	}
	b, ok := a.Backend.(interface{ Vanished(id string) (bool, error) })
	if !ok {
		return true, nil
	}
	return b.Vanished(id)
}

func (hs *Handlers) Redeliver(ctx context.Context) {
	h := hs.h
	ids, err := h.angelus.Spool.Arias()
	if err != nil {
		slog.Error("redeliver: list the spool", "err", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		gone, err := h.angelus.vanished(id)
		if err != nil {
			slog.Warn("redeliver: nobody knows whether the aria is gone; its spool is kept", "id", id, "err", err)
			continue
		}
		if gone {
			slog.Warn("redeliver: the aria is gone; dropping its spool", "id", id)
			if err := h.angelus.Spool.Remove(id); err != nil {
				slog.Warn("spool remove", "id", id, "err", err)
			}
			continue
		}
		if _, err := h.restoreByID(ctx, id, wokeByRestart); err != nil {
			slog.Error("redeliver: wake", "id", id, "err", err)
		}
	}
}
