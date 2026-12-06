package store

import (
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

type Studied struct {
	b  *XwalBackend
	id string
}

func (b *XwalBackend) Studied(sourceFormID string) (*Studied, error) {
	if _, err := b.form(sourceFormID); err != nil {
		return nil, err
	}
	return &Studied{b: b, id: sourceFormID}, nil
}

func (s *Studied) ID() string { return s.id }

func (s *Studied) State() form.Snapshot {
	snap, err := s.b.FormState(s.id)
	if err != nil {
		return form.Snapshot{}
	}
	return studyState(snap)
}

func (s *Studied) Version() uint64 {
	at, err := s.b.FormAt(s.id)
	if err != nil {
		return 0
	}
	return at.Version
}

func (s *Studied) PatchesBetween(after, upTo uint64) ([]VersionedPatch, error) {
	ps, err := s.b.FormPatchesBetween(s.id, after, upTo)
	if err != nil {
		return nil, err
	}
	out := make([]VersionedPatch, 0, len(ps))
	for _, vp := range ps {
		if p := studyPatch(vp.Patch); !p.IsIdentity() {
			out = append(out, VersionedPatch{Version: vp.Version, Patch: p})
		}
	}
	return out, nil
}

func (s *Studied) StateAt(version uint64) (form.Snapshot, error) {
	snap, err := s.b.FormStateAt(s.id, version)
	if err != nil {
		return form.Snapshot{}, err
	}
	return studyState(snap), nil
}

func studyBookkeeping(k string) bool {
	return k == KeyCheckpointMarks || strings.HasPrefix(k, KeyCheckpointMarks+".") ||
		k == TombstoneKey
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
	hidden := false
	for _, ent := range p.Entries() {
		if studyBookkeeping(ent.Key) {
			hidden = true
			break
		}
	}
	if !hidden {
		return p
	}
	set := map[string]json.RawMessage{}
	var drops []string
	for _, ent := range p.Entries() {
		switch {
		case ent.Key == TombstoneKey && !ent.IsRemoval():
			set[form.KeyLibrettoAlive] = json.RawMessage("false")
		case studyBookkeeping(ent.Key):
		case ent.IsRemoval():
			drops = append(drops, ent.Key)
		default:
			set[ent.Key] = ent.New
		}
	}
	return form.Build(form.Snapshot{}, set, drops)
}
