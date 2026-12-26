package store

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
)

type Studied struct {
	id       string
	form     func() (*Form, error)
	migrated uint64
}

func (b *XwalBackend) Studied(sourceFormID string) (*Studied, error) {
	if _, err := b.form(sourceFormID); err == nil {
		return &Studied{id: sourceFormID, migrated: b.migratedAt[sourceFormID], form: func() (*Form, error) { return b.form(sourceFormID) }}, nil
	} else if f, ok := b.legacyHusk(sourceFormID); ok {
		return &Studied{id: sourceFormID, form: func() (*Form, error) { return f, nil }}, nil
	} else {
		return nil, err
	}
}

func (s *Studied) ID() string { return s.id }

func (s *Studied) State() form.Snapshot {
	f, err := s.form()
	if err != nil {
		return form.Snapshot{}
	}
	snap, _ := f.Snapshot()
	return studyState(snap)
}

func (s *Studied) Version() uint64 {
	f, err := s.form()
	if err != nil {
		return 0
	}
	return f.Read().Version
}

func (s *Studied) PatchesBetween(after, upTo uint64) ([]VersionedPatch, error) {
	f, err := s.form()
	if err != nil {
		return nil, err
	}
	ps, err := f.PatchesBetween(after, upTo)
	if err != nil {
		return nil, err
	}
	out := make([]VersionedPatch, 0, len(ps))
	for _, vp := range ps {
		p := studyPatch(vp.Patch)
		if s.migrated > 0 && vp.Version == s.migrated {
			p = p.Without(reshapedByMigration)
		}
		if !p.IsIdentity() {
			out = append(out, VersionedPatch{Version: vp.Version, Patch: p})
		}
	}
	return out, nil
}

func (s *Studied) Cut(version uint64) bool {
	f, err := s.form()
	if err != nil {
		return false
	}
	return version < f.PatchFloor()
}

func FormGone(err error) bool {
	return errors.Is(err, xwal.ErrUnknownTrunk)
}

func (s *Studied) StateAt(version uint64) (form.Snapshot, error) {
	f, err := s.form()
	if err != nil {
		return form.Snapshot{}, err
	}
	snap, err := f.StateAt(version)
	if err != nil {
		return form.Snapshot{}, err
	}
	return studyState(snap), nil
}

func reshapedByMigration(k string) bool {
	return form.HarnessKey(k) || k == StudiesKey || strings.HasPrefix(k, StudiesKey+".")
}

func studyBookkeeping(k string) bool {
	return k == KeyCheckpointMarks || strings.HasPrefix(k, KeyCheckpointMarks+".") ||
		k == TombstoneKey || k == form.TombstoneHuskKey || k == legacyLibrettoAtKey || k == legacyLibrettoRefsKey
}

func studyState(snap form.Snapshot) form.Snapshot {
	dead := form.RuntimeHas(snap, TombstoneKey)
	out := snap
	for k := range snap.All() {
		if studyBookkeeping(k) {
			out = out.DeletePath(k)
		}
	}
	if dead {
		out = out.SetPath(form.KeyLibrettoAlive, json.RawMessage("false"))
	}
	return out
}

func studyPatch(p message.Patch) message.Patch {
	out := p.Without(studyBookkeeping)
	if e, ok := p.Entry(TombstoneKey); ok && !e.IsRemoval() {
		beside := form.Snapshot{}.SetPath(legacyLibrettoAtKey, json.RawMessage("0"))
		out = form.Merge(out, form.Build(beside, map[string]json.RawMessage{form.KeyLibrettoAlive: json.RawMessage("false")}, nil))
	}
	return out
}
