package store

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/jack-work/figaro/figwal/xwal"
)

type Quarantined = xwal.Quarantined

type QuarantineRelease = xwal.QuarantineRelease

var ErrNotQuarantinedAt = xwal.ErrNotQuarantined

func (b *XwalBackend) QuarantineDir() string {
	return filepath.Join(filepath.Dir(b.root), "quarantine")
}

func (b *XwalBackend) ScanQuarantine() ([]Quarantined, error) {
	return b.store.trunks.ScanQuarantine()
}

func (b *XwalBackend) ReleaseQuarantine(id, channel string, offset int64, apply bool) (QuarantineRelease, error) {
	if apply && !b.forgetAtRest(id) {
		return QuarantineRelease{}, fmt.Errorf("%w: %s", ErrFormBusy, id)
	}
	plan, err := b.store.trunks.ReleaseQuarantine(id, channel, offset, b.QuarantineDir(), false)
	if err != nil || !apply {
		return plan, err
	}
	rel, err := b.store.trunks.ReleaseQuarantine(id, plan.Channel, offset, b.QuarantineDir(), true)
	b.forgetAfterTheCut(id)
	b.doubtWhatItDeclares(id)
	if err == nil {
		b.finishPassedOver(id, plan.Channel)
		if plan.Channel == chanForm {
			err = b.keepScopesBehindTheCut(id, rel)
		}
	}
	return rel, err
}

var ErrFormBusy = errors.New("quarantine: nothing was cut, a write to the figaro's form is still landing; release it again")

func (b *XwalBackend) forgetAtRest(id string) bool {
	return b.forget(id, (*Form).CloseAtRest)
}

func (b *XwalBackend) forgetAfterTheCut(id string) {
	b.forget(id, func(f *Form) bool { f.Close(); return true })
}

func (b *XwalBackend) forget(id string, closed func(*Form) bool) bool {
	b.forgetReadable(id)
	b.mu.Lock()
	defer b.mu.Unlock()
	if f := b.forms[id]; f != nil && !closed(f) {
		return false
	}
	delete(b.open, id)
	delete(b.forms, id)
	delete(b.metas, id)
	return true
}
