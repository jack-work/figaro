package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type StudyDecl struct {
	Studies  []string
	Version  uint64
	Changed  bool
	Declared map[string]json.RawMessage
}

func (b *XwalBackend) StudyForm(observerID, sourceFormID string, keys []string) (StudyDecl, error) {
	globs := form.StudyGlobsFor(keys)
	for _, g := range globs {
		if slices.Contains(strings.Split(g, "."), "$") {
			return StudyDecl{}, fmt.Errorf("study: %q: '$' is not a glob segment", g)
		}
	}
	if b.Buried(sourceFormID) {
		return StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)
	}
	if err := checkIndexIDs(sourceFormID, observerID); err != nil {
		return StudyDecl{}, err
	}
	if _, err := b.studiesOfBoundForm(observerID); err != nil {
		return StudyDecl{}, fmt.Errorf("study: %s: %w", observerID, err)
	}
	src, err := b.FormAt(sourceFormID)
	if err != nil {
		return StudyDecl{}, fmt.Errorf("%s: no such form: %w", sourceFormID, err)
	}
	added, err := b.retainStudy(sourceFormID, observerID, src.Version)
	if errors.Is(err, ErrFormSealed) && b.goingNow(sourceFormID) {
		return StudyDecl{}, fmt.Errorf("%w: %s", ErrSourceGoing, sourceFormID)
	}
	if errors.Is(err, ErrFormSealed) {
		return StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)
	}
	if err != nil {
		return StudyDecl{}, err
	}
	if hook := b.studyRegistered; hook != nil {
		hook(observerID, sourceFormID)
	}
	set := map[string]json.RawMessage{form.StudyPath(sourceFormID): json.RawMessage("true")}
	for _, g := range globs {
		set[form.StudyGlobPath(sourceFormID, g)] = json.RawMessage("true")
	}
	decl, err := b.declareStudyPaths(observerID, form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		if added {
			b.unregisterUndeclared(sourceFormID, observerID)
		}
		return StudyDecl{}, err
	}
	b.registerAgainIfDropped(sourceFormID, observerID, src.Version)
	if hook := b.studyLanded; hook != nil {
		hook(observerID, sourceFormID)
	}
	if b.goneOrGoing(sourceFormID) {
		b.withdrawStudy(observerID, sourceFormID)
		if b.goingNow(sourceFormID) {
			return StudyDecl{}, fmt.Errorf("%w: %s", ErrSourceGoing, sourceFormID)
		}
		return StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)
	}
	return decl, nil
}

func (b *XwalBackend) unregisterUndeclared(source, studier string) {
	if _, err := b.removeStrayEntry(source, studier); err != nil {
		slog.Warn("study: a registration nobody declares left for the sweep", "aria", studier, "form", source, "err", err)
	}
}

func (b *XwalBackend) registerAgainIfDropped(source, studier string, from uint64) {
	e, held, err := b.studyEntry(source, studier)
	if err != nil || (held && !e.Dropped) {
		return
	}
	if _, err := b.retainStudy(source, studier, from); err != nil && !errors.Is(err, ErrFormSealed) {
		slog.Warn("study: a drop between the register and the declare left the study for the sweep", "aria", studier, "form", source, "err", err)
	}
}

func (b *XwalBackend) DropForm(observerID, sourceFormID string) (StudyDecl, error) {
	if err := checkIndexIDs(sourceFormID, observerID); err != nil {
		if decl, dropped, derr := b.dropMalformedStudy(observerID, sourceFormID); dropped || derr != nil {
			return decl, derr
		}
		return StudyDecl{}, err
	}
	declared, err := b.studiesOfBoundForm(observerID)
	if err != nil {
		return StudyDecl{}, err
	}
	if !slices.Contains(declared, sourceFormID) {
		return StudyDecl{Studies: declared}, nil
	}
	if err := b.dropStudy(sourceFormID, observerID); err != nil {
		return StudyDecl{}, err
	}
	remove := []string{form.StudyPath(sourceFormID), form.StudyKeysKey + "." + sourceFormID}
	return b.declareStudyPaths(observerID, form.Build(form.Snapshot{}, nil, remove))
}

var betweenStudyWriteAndRead = func(string) {}

func RefuseKeyedCastStudy(snap form.KeyGetter, roleID string) error {
	if !slices.Contains(form.Studies(snap), roleID) {
		return nil
	}
	if keys := form.StudyKeys(snap, roleID); keys != nil {
		return fmt.Errorf("already studying %s with keys %s: drop it first to cast it", roleID, strings.Join(keys, ","))
	}
	return nil
}

func (b *XwalBackend) dropMalformedStudy(observerID, member string) (StudyDecl, bool, error) {
	at, err := b.FormAt(observerID)
	if err != nil {
		return StudyDecl{}, false, err
	}
	set := map[string]json.RawMessage{}
	for _, key := range []string{form.StudiesKey, form.StudyKeysKey} {
		raw, ok := at.Snapshot.Get(key)
		if !ok {
			continue
		}
		var members map[string]json.RawMessage
		if json.Unmarshal(raw, &members) != nil {
			continue
		}
		if _, held := members[member]; !held {
			continue
		}
		delete(members, member)
		obj, err := json.Marshal(members)
		if err != nil {
			return StudyDecl{}, false, err
		}
		set[key] = obj
	}
	if len(set) == 0 {
		return StudyDecl{}, false, nil
	}
	if _, _, err := b.ApplyFormEffectPrivilegedIf(observerID, form.Build(at.Snapshot, set, nil), at.Version); err != nil {
		return StudyDecl{}, false, fmt.Errorf("drop %q: the bound form moved; drop it again: %w", member, err)
	}
	after, err := b.FormState(observerID)
	if err != nil {
		return StudyDecl{}, true, err
	}
	return StudyDecl{Studies: form.Studies(after), Changed: true}, true, nil
}

func (b *XwalBackend) declareStudyPaths(observerID string, patch form.Patch) (StudyDecl, error) {
	_, applied, err := b.ApplyFormEffectPrivilegedIf(observerID, patch, 0)
	if err != nil {
		return StudyDecl{}, err
	}
	betweenStudyWriteAndRead(observerID)
	decl, err := b.declaredNow(observerID)
	decl.Changed = err == nil && !applied.IsIdentity()
	return decl, err
}

func (b *XwalBackend) declaredNow(observerID string) (StudyDecl, error) {
	at, err := b.FormAt(observerID)
	if err != nil {
		return StudyDecl{}, err
	}
	declared := map[string]json.RawMessage{}
	for _, k := range []string{form.StudiesKey, form.StudyKeysKey} {
		raw, _ := at.Snapshot.Get(k)
		declared[k] = raw
	}
	return StudyDecl{Studies: form.Studies(at.Snapshot), Version: at.Version, Declared: declared}, nil
}

// KindWord: both halves of study, the agent's and the hub's, must agree about
// what is study-able, and one wording is one rule.
func KindWord(kind string) string {
	switch kind {
	case string(kindOutfit):
		return "outfit, not a form"
	case "":
		return "node of no kind"
	default:
		return "figaro, not an unbound form"
	}
}

func RequireStudyTarget(b Backend, observerID, targetID string) error {
	n, err := studyTargetNode(b, targetID)
	if err != nil {
		return err
	}
	switch n.Kind {
	case string(kindForm):
		return nil
	case string(kindConversation):
		if strings.TrimPrefix(targetID, "@") == strings.TrimPrefix(observerID, "@") {
			return fmt.Errorf("%s is this figaro: a figaro does not study its own bound form (its writes would come back to it as reminders)", targetID)
		}
		return nil
	}
	return fmt.Errorf("%s is a %s: study takes an unbound form or another figaro", targetID, KindWord(n.Kind))
}

func RequireCastTarget(b Backend, formID string) error {
	n, err := studyTargetNode(b, formID)
	if err != nil {
		return err
	}
	if n.Kind != string(kindForm) {
		return fmt.Errorf("%s is a %s: cast takes unbound forms (an outfit is a seed, a bound form is private to its figaro)", formID, KindWord(n.Kind))
	}
	return nil
}

func studyTargetNode(b Backend, id string) (NodeView, error) {
	if b == nil {
		return NodeView{}, fmt.Errorf("study: ephemeral aria has no store")
	}
	n, ok := b.Node(id)
	if buried, can := b.(interface{ Buried(string) bool }); can && buried.Buried(id) {
		ok = false
	}
	if !ok {
		return NodeView{}, fmt.Errorf("%s: no such form", id)
	}
	return n, nil
}

// StudiedBy reads the durable bound form, not an in-memory mirror of it.
func (b *XwalBackend) StudiedBy(observerID string) ([]string, error) {
	return b.studiesOfBoundForm(observerID)
}

func (b *XwalBackend) studiesOfBoundForm(observerID string) ([]string, error) {
	snap, err := b.FormState(observerID)
	if err != nil {
		return nil, err
	}
	return form.ReadStudies(snap)
}

func (b *XwalBackend) withdrawStudy(observerID, sourceFormID string) {
	if _, err := b.DropForm(observerID, sourceFormID); err != nil {
		slog.Warn("study: a study of a form being deleted not withdrawn", "aria", observerID, "form", sourceFormID, "err", err)
		return
	}
	if err := b.SettleDroppedStudy(observerID, sourceFormID); err != nil {
		slog.Warn("study: a withdrawn study not settled", "aria", observerID, "form", sourceFormID, "err", err)
	}
}

func (b *XwalBackend) DropGoneStudy(observerID, sourceFormID string) error {
	if gone, err := b.store.trunks.Vanished(sourceFormID); err != nil || !gone {
		return err
	}
	return b.endStudy(observerID, sourceFormID)
}

func (b *XwalBackend) endStudy(observerID, sourceFormID string) error {
	declared, err := b.studiesOfBoundForm(observerID)
	if err != nil {
		return err
	}
	if slices.Contains(declared, sourceFormID) {
		if _, err := b.DropForm(observerID, sourceFormID); err != nil {
			return err
		}
	}
	if err := b.SettleDroppedStudy(observerID, sourceFormID); err != nil {
		return err
	}
	b.store.forgetObserved(observerID, sourceFormID)
	return nil
}
