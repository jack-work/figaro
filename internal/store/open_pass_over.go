package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"syscall"

	"github.com/jack-work/figaro/api/form"
)

var errNotWritten = errors.New("the store takes no write")

var stopsAnOpen = []error{errNotWritten, ErrFormUnavailable, syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS, syscall.EMFILE, syscall.ENFILE, ErrClosed, context.Canceled}

func isTheWholeStores(err error) bool {
	return slices.ContainsFunc(stopsAnOpen, func(whole error) bool { return errors.Is(err, whole) })
}

func passOver(step, id string, err error) error {
	if err == nil || isTheWholeStores(err) {
		return err
	}
	slog.Error("opening the store: one figaro or form cannot be read and is passed over; the open goes on",
		"step", step, "id", id, "err", err, "see", "figaro doctor quarantine ls")
	return nil
}

func (b *XwalBackend) finishPassedOver(id, channel string) {
	switch channel {
	case chanForm:
		b.finishFormPassedOver(id)
	case chanIR:
		if err := b.retainLegacyWindow(id, nil); err != nil {
			slog.Warn("quarantine: what a released figaro was shown is not kept for it", "id", id, "err", err)
		}
	}
}

func (b *XwalBackend) finishFormPassedOver(id string) {
	kind, here := b.store.trunks.Kind(id)
	if !here || b.Buried(id) {
		return
	}
	if _, err := b.renameOne(id, form.MigrateRuntimeNames); err != nil {
		slog.Warn("a form the upgrade passed over keeps its old runtime names", "id", id, "err", err)
		return
	}
	r, err := b.migrateOneForm(id, kind, formMigrations)
	if err != nil {
		r.notes = append(r.notes, err.Error())
	}
	for _, note := range r.notes {
		slog.Warn("a form the upgrade passed over is not migrated", "id", id, "note", note)
	}
	if b.carriesUnmirroredQuota(id) {
		b.settleQuotaAtOpen(id)
	}
	if _, err := b.studiesOfBoundForm(id); err != nil {
		slog.Warn("the studies of a form the upgrade passed over still cannot be read; until they can it takes no study and no drop", "id", id, "err", err)
		return
	}
	b.retainDeclared(id)
}

func (b *XwalBackend) keepUnreadableObservers(source, stump string, unreadable []string) error {
	if len(unreadable) == 0 {
		return nil
	}
	observers, known := b.legacyObservers(stump)
	for _, id := range unreadable {
		if known && !slices.Contains(observers, strings.TrimPrefix(id, "@")) {
			continue
		}
		err := b.putStudyEntry(source, id, StudyEntry{})
		if errors.Is(err, ErrFormSealed) || errors.Is(err, errSourceGone) {
			continue
		}
		if err := passOver("keeping what an unreadable figaro studies", source, err); err != nil {
			return err
		}
	}
	return nil
}

func (b *XwalBackend) legacyObservers(stump string) (ids []string, known bool) {
	f, err := OpenForm(&stumpFormLog{store: b.store, stump: stump})
	if err != nil {
		return nil, false
	}
	defer f.Close()
	raw, ok := f.Read().Snapshot.Get(legacyLibrettoRefsKey)
	if !ok || json.Unmarshal(raw, &ids) != nil {
		return nil, false
	}
	for i := range ids {
		ids[i] = strings.TrimPrefix(ids[i], "@")
	}
	return ids, true
}
