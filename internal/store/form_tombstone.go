package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jack-work/figaro/api/form"
)

const TombstoneKey = form.TombstoneKey

var ErrFormClosed = errors.New("form is closed")

var ErrFormUnavailable = errors.New("form unavailable")

var ErrSeqConditional = errors.New("a write with a client seq may not carry Assert or IfVersion: its refusal is not durable, so a resend after a restart could be judged against a different form")

var ErrFormMoved = errors.New("form moved")

func (f *Form) Tombstone(reason string) (uint64, error) {
	if snap, v := f.Snapshot(); form.RuntimeHas(snap, TombstoneKey) {
		return v, nil
	}
	if reason == "" {
		reason = "deleted"
	}
	raw, err := json.Marshal(reason)
	if err != nil {
		return 0, err
	}
	snap, _ := f.Snapshot()
	v, _, err := f.ApplyEffectPrivileged(
		form.RuntimeSet(snap, map[string]json.RawMessage{TombstoneKey: raw}), 0)
	if err != nil {
		return 0, err
	}
	f.sealed.Store(true)
	return v, nil
}

func (f *Form) Tombstoned() bool {
	snap, _ := f.Snapshot()
	return form.RuntimeHas(snap, TombstoneKey)
}

var ErrFormSealed = errors.New("form is tombstoned: no further patches")

var errSealed = ErrFormSealed

func (f *Form) Subscribed() bool { return len(*f.subs.Load()) > 0 }

func (f *Form) Reclaimable() bool {
	if !f.Tombstoned() {
		return false
	}
	return len(*f.subs.Load()) == 0
}

const TombstoneHuskKey = form.TombstoneHuskKey

func sealedFor(snap form.Snapshot) (sealed, husk bool) {
	if !form.RuntimeHas(snap, TombstoneKey) {
		return false, false
	}
	raw, ok := snap.Get(TombstoneHuskKey)
	return true, ok && string(raw) == "true"
}

func sealedForUnlink(snap form.Snapshot) bool {
	raw, ok := snap.Get(TombstoneHuskKey)
	return form.RuntimeHas(snap, TombstoneKey) && ok && string(raw) == "false"
}

const (
	movedAway     = "moved"
	deletedReason = "deleted"
)

func sealedBecause(snap form.Snapshot) string {
	raw, _ := snap.Get(TombstoneKey)
	var reason string
	_ = json.Unmarshal(raw, &reason)
	return reason
}

func sealedToDelete(snap form.Snapshot) bool {
	return snap.Has(TombstoneHuskKey) && sealedBecause(snap) == deletedReason
}

func (f *Form) seal(reason string, ifVersion uint64, keep func(patched, present form.Snapshot) (bool, error)) (bool, error) {
	w, husk := sealWrite(reason, ifVersion, keep)
	t, err := f.submit(w)
	if err != nil {
		return false, err
	}
	if _, _, err := f.Await(context.Background(), t); err != nil {
		return false, err
	}
	f.sealed.Store(true)
	return *husk, nil
}

func sealWrite(reason string, ifVersion uint64, keep func(patched, present form.Snapshot) (bool, error)) (*formWrite, *bool) {
	why, _ := json.Marshal(reason)
	husk := new(bool)
	return &formWrite{priv: true, sealing: true, ifVersion: ifVersion, decide: func(patched, present form.Snapshot) (form.Patch, form.Patch, error) {
		if sealed, kept := sealedFor(patched); sealed {
			*husk = kept
			return form.Patch{}, form.Patch{}, nil
		}
		kept, err := keep(patched, present)
		if err != nil {
			return form.Patch{}, form.Patch{}, err
		}
		*husk = kept
		decided, _ := json.Marshal(kept)
		p := form.RuntimeSet(patched, map[string]json.RawMessage{TombstoneKey: why, TombstoneHuskKey: decided})
		if patched.Has(targetAriaKey) {
			p = form.Merge(p, form.Build(patched, nil, []string{targetAriaKey}))
		}
		return p, form.Patch{}, nil
	}}, husk
}

func (f *Form) letHuskGo(studied func(present form.Snapshot) bool) (bool, error) {
	var gone bool
	t, err := f.submit(&formWrite{priv: true, sealing: true, decide: func(patched, present form.Snapshot) (form.Patch, form.Patch, error) {
		gone = false
		sealed, husk := sealedFor(patched)
		if !sealed || studied(present) {
			return form.Patch{}, form.Patch{}, nil
		}
		gone = true
		if !husk && sealedForUnlink(patched) {
			return form.Patch{}, form.Patch{}, nil
		}
		return form.Build(patched, map[string]json.RawMessage{TombstoneHuskKey: json.RawMessage("false")}, nil), form.Patch{}, nil
	}})
	if err != nil {
		return false, err
	}
	if _, _, err := f.Await(context.Background(), t); err != nil {
		return false, err
	}
	return gone, nil
}

func (b *XwalBackend) finishSealedDeletesAtOpen() error {
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	ids := make([]string, 0, len(b.buried))
	for id := range b.buried {
		ids = append(ids, id)
	}
	b.ttlMu.Unlock()
	b.store.trunks.BarUntilUnlinked(b.store.stillHere(ids))
	for _, id := range ids {
		if _, ok := b.store.trunks.Kind(id); !ok {
			continue
		}
		if meta, err := b.Meta(id); err != nil || meta == nil || meta.Husk {
			continue
		}
		snap, err := b.FormState(id)
		if err != nil || !sealedForUnlink(snap) || sealedBecause(snap) == movedAway || b.departing(id) {
			continue
		}
		b.dropHandle(id)
		b.forgetReadable(id)
		b.dropForm(id)
		if err := b.store.removeLeaf(id, nil, b.unlinked); err != nil {
			slog.Warn("delete: a form sealed for its unlink is not unlinked yet", "form", id, "err", err)
		}
	}
	return nil
}
