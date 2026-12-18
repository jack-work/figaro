package store

import (
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type PendingStudy struct {
	Holder string
	Role   string
	Form   string
}

type SourceGoingError struct{ Forms []string }

func (e *SourceGoingError) Error() string {
	return ErrSourceGoing.Error() + ": " + strings.Join(e.Forms, ", ")
}

func (e *SourceGoingError) Is(target error) bool { return target == ErrSourceGoing }

func (b *XwalBackend) SetGoingCleared(f func(id string)) {
	if f == nil {
		b.goingCleared.Store(nil)
		return
	}
	b.goingCleared.Store(&f)
}

func (b *XwalBackend) SourceGoing(id string) bool { return b.goingNow(id) }

func (b *XwalBackend) ClearRoleStudyUnresolved(holder, source string) error {
	_, err := b.ApplyFormPrivileged(holder, form.Build(form.Snapshot{}, nil, []string{form.RoleUnresolvedStudyKey + "." + source}))
	return err
}

func (b *XwalBackend) writeHolderKey(holder, path string, value json.RawMessage) error {
	_, err := b.ApplyFormPrivileged(holder, form.Build(form.Snapshot{}, map[string]json.RawMessage{path: value}, nil))
	return err
}

func (b *XwalBackend) MarkRoleStudyPending(holder, role, source string) error {
	raw, _ := json.Marshal(role)
	return b.writeHolderKey(holder, form.RolePendingStudyKey+"."+source, raw)
}

func (b *XwalBackend) ClearRoleStudyPending(holder, source string) error {
	_, err := b.ApplyFormPrivileged(holder, form.Build(form.Snapshot{}, nil, []string{form.RolePendingStudyKey + "." + source}))
	return err
}

func (b *XwalBackend) SetRoleStudyUnresolved(holder, source, why string) error {
	raw, _ := json.Marshal(why)
	return b.writeHolderKey(holder, form.RoleUnresolvedStudyKey+"."+source, raw)
}

func (b *XwalBackend) RoleStudiesPending(source string) ([]PendingStudy, error) {
	var out []PendingStudy
	for _, n := range b.store.Nodes() {
		if n.ID == rootID || isReservedStump(n.ID) || b.Buried(n.ID) {
			continue
		}
		snap, err := b.peekFormState(n.ID)
		if err != nil {
			continue
		}
		raw, ok := snap.Get(form.RolePendingStudyKey)
		if !ok {
			continue
		}
		var entries map[string]string
		if json.Unmarshal(raw, &entries) != nil {
			continue
		}
		for formID, role := range entries {
			if source == "" || source == formID {
				out = append(out, PendingStudy{Holder: n.ID, Role: role, Form: formID})
			}
		}
	}
	return out, nil
}
