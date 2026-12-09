package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
)

type StudyDecl struct {
	Studies []string // the declared set as it stands
	Version uint64   // bound form version this set landed at; 0 if nothing was written
	Changed bool     // whether this call wrote
}

func (b *XwalBackend) StudyForm(observerID, sourceFormID string, keys []string) (StudyDecl, error) {
	keys = form.NormalizeStudyKeys(keys)
	if b.Buried(sourceFormID) {
		return StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)
	}
	if err := checkIndexIDs(sourceFormID, observerID); err != nil {
		return StudyDecl{}, err
	}
	src, err := b.FormAt(sourceFormID)
	if err != nil {
		return StudyDecl{}, fmt.Errorf("%s: no such form: %w", sourceFormID, err)
	}
	from := src.Version
	for attempt := 0; attempt < studyAttempts; attempt++ {
		at, err := b.FormAt(observerID)
		if err != nil {
			return StudyDecl{}, err
		}
		studies, version := studiesOf(at.Snapshot), at.Version
		if slices.Contains(studies, sourceFormID) {
			if held := form.StudyKeys(at.Snapshot, sourceFormID); !slices.Equal(held, keys) {
				return StudyDecl{}, fmt.Errorf("already studying %s with keys %s: drop it first to change them", sourceFormID, describeKeys(held))
			}
			if _, err := b.retainStudy(sourceFormID, observerID, from); err != nil {
				slog.Warn("study: declared, the index entry left for the sweep",
					"aria", observerID, "form", sourceFormID, "err", err)
			}
			return StudyDecl{Studies: studies}, nil
		}
		next := append(append([]string(nil), studies...), sourceFormID)
		landed, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, keys: keys}, version)
		if err == nil {
			if _, err := b.retainStudy(sourceFormID, observerID, from); err != nil {
				slog.Warn("study: declared but not indexed; the next sweep indexes it",
					"aria", observerID, "form", sourceFormID, "err", err)
			}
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
			return StudyDecl{Studies: next, Version: landed, Changed: true}, nil
		}
		if !errors.Is(err, ErrFormMoved) {
			return StudyDecl{}, err
		}
		backoff(attempt)
	}
	return StudyDecl{}, fmt.Errorf("study: the bound form would not hold still after %d attempts",
		studyAttempts)
}

var studyAttempts = 32

// backoff breaks the lockstep of N writers of one bound form; tiny because the
// writes themselves are milliseconds.
func backoff(attempt int) {
	d := time.Duration(attempt+1) * 200 * time.Microsecond
	if d > 5*time.Millisecond {
		d = 5 * time.Millisecond
	}
	time.Sleep(d)
}

func (b *XwalBackend) DropForm(observerID, sourceFormID string) (StudyDecl, error) {
	for attempt := 0; attempt < studyAttempts; attempt++ {
		at, err := b.FormAt(observerID)
		if err != nil {
			return StudyDecl{}, err
		}
		studies := studiesOf(at.Snapshot)
		idx := slices.Index(studies, sourceFormID)
		if idx < 0 {
			return StudyDecl{Studies: studies}, nil
		}
		if err := b.dropStudy(sourceFormID, observerID); err != nil {
			return StudyDecl{}, err
		}
		next := slices.Delete(append([]string(nil), studies...), idx, idx+1)
		v, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, clear: form.StudyKeys(at.Snapshot, sourceFormID) != nil, last: onlyStudyKeys(at.Snapshot, sourceFormID)}, at.Version)
		if err == nil {
			return StudyDecl{Studies: next, Version: v, Changed: true}, nil
		}
		if !errors.Is(err, ErrFormMoved) {
			return StudyDecl{}, err
		}
		backoff(attempt)
	}
	return StudyDecl{}, fmt.Errorf("drop: the bound form would not hold still after %d attempts", studyAttempts)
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
	return studiesOf(snap), nil
}

// setStudies is guarded by the bound form version so two arias studying at once
// cannot overwrite each other's declaration.
func (b *XwalBackend) setStudies(observerID string, ids []string, edit studyKeysEdit, ifVersion uint64) (uint64, error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	raw, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	set := map[string]json.RawMessage{StudiesKey: raw}
	var remove []string
	switch {
	case len(edit.keys) > 0:
		k, err := json.Marshal(edit.keys)
		if err != nil {
			return 0, err
		}
		set[studyKeysPath(edit.source)] = k
	case edit.clear && edit.last:
		remove = append(remove, form.StudyKeysKey)
	case edit.clear:
		remove = append(remove, studyKeysPath(edit.source))
	}
	if snap, err := b.FormState(observerID); err == nil {
		if old, ok := form.LegacyName(StudiesKey); ok && snap.Has(old) {
			remove = append(remove, old)
		}
	}
	version, _, err := b.ApplyFormEffectPrivilegedIf(observerID,
		form.Build(form.Snapshot{}, set, remove), ifVersion)
	return version, err
}

type studyKeysEdit struct {
	source string
	keys   []string
	clear  bool
	last   bool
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

// DropGoneStudy ends a study whose source is no longer in this store, once the
// studier has been told of its death; it does nothing while the source is here
// or the study is not declared.
func (b *XwalBackend) DropGoneStudy(observerID, sourceFormID string) error {
	if _, here := b.store.trunks.Kind(sourceFormID); here {
		return nil
	}
	at, err := b.FormAt(observerID)
	if err != nil {
		return err
	}
	if slices.Contains(studiesOf(at.Snapshot), sourceFormID) {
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
