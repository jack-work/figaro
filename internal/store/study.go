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
	"github.com/jack-work/figaro/figwal/xwal"
)

type StudyDecl struct {
	Studies []string // the declared set as it stands
	Version uint64   // bound form version this set landed at; 0 if nothing was written
	Changed bool     // whether this call wrote
}

// StudyForm mints, seeds, retains and follows the libretto, then the bound form
// declares it. Idempotent: the bound form is a set and the refcount is derived
// from the bound forms.
func (b *XwalBackend) StudyForm(observerID, sourceFormID string, keys []string) (StudyDecl, error) {
	keys = form.NormalizeStudyKeys(keys)
	lib, err := b.libretto(sourceFormID)
	if err != nil {
		return StudyDecl{}, err
	}
	// A ref move is idempotent: a retry costs no durable write and a release
	// that never retained is a no-op.
	declared := false
	defer func() {
		if !declared {
			if _, err := lib.Release(observerID); err != nil {
				slog.Warn("study: could not release after a failed attempt",
					"aria", observerID, "form", sourceFormID, "err", err)
			}
		}
	}()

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
			// The bound form already declares it: make the backref agree.
			if _, err := lib.Retain(observerID); err != nil {
				return StudyDecl{}, err
			}
			declared = true
			return StudyDecl{Studies: studies}, nil
		}
		// Libretto first: the reverse leaves a bound form naming a libretto nothing counted.
		if _, err := lib.Retain(observerID); err != nil {
			return StudyDecl{}, err
		}
		next := append(append([]string(nil), studies...), sourceFormID)
		landed, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, keys: keys}, version)
		if err == nil {
			declared = true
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

// DropForm is the inverse, in the inverse order. Dropping a form since deleted
// is legal: the subscription goes, the bound form stops naming it, the copy stays.
func (b *XwalBackend) DropForm(observerID, sourceFormID string) (StudyDecl, error) {
	var studies []string
	var landed uint64
	// The declaration must be gone before the count comes down: releasing
	// after exhausted retries would under-count a libretto a bound form still
	// names, which the sweep cannot tell from a legitimate observer.
	undeclared := false
	for attempt := 0; attempt < studyAttempts; attempt++ {
		at, err := b.FormAt(observerID)
		if err != nil {
			return StudyDecl{}, err
		}
		studies = studiesOf(at.Snapshot)
		version := at.Version
		idx := slices.Index(studies, sourceFormID)
		if idx < 0 {
			return StudyDecl{Studies: studies}, nil
		}
		// Bound form first, so a crash between the two over-counts rather than under-counts.
		next := slices.Delete(append([]string(nil), studies...), idx, idx+1)
		v, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, clear: form.StudyKeys(at.Snapshot, sourceFormID) != nil, last: onlyStudyKeys(at.Snapshot, sourceFormID)}, version)
		if err != nil {
			if errors.Is(err, ErrFormMoved) {
				backoff(attempt)
				continue
			}
			return StudyDecl{}, err
		}
		studies, landed = next, v
		undeclared = true
		break
	}
	if !undeclared {
		return StudyDecl{Studies: studies}, fmt.Errorf(
			"drop: the bound form would not hold still after %d attempts (the study stands, and so does its reference)",
			studyAttempts)
	}
	decl := StudyDecl{Studies: studies, Version: landed, Changed: true}
	lib, err := b.libretto(sourceFormID)
	if err != nil {
		return decl, err
	}
	if _, err := lib.Release(observerID); err != nil {
		return decl, err
	}
	return decl, nil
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
	if !ok {
		return NodeView{}, fmt.Errorf("%s: no such form", id)
	}
	return n, nil
}

// StudiedBy reads the durable bound form, not an in-memory mirror of it.
func (b *XwalBackend) StudiedBy(observerID string) ([]string, error) {
	return b.studiesOfBoundForm(observerID)
}

func (b *XwalBackend) Libretto(sourceFormID string) (*Libretto, error) {
	return b.libretto(sourceFormID)
}

// libretto keeps one instance per source: the fold is a goroutine per
// libretto, not per observer.
func (b *XwalBackend) libretto(sourceFormID string) (*Libretto, error) {
	lib, err := b.librettoInstance(sourceFormID)
	if err != nil {
		return nil, err
	}
	if !lib.Following() && !lib.SourceGone() {
		if err := b.attach(lib, sourceFormID); err != nil {
			slog.Info("libretto: not following its source",
				"libretto", lib.ID(), "source", sourceFormID, "err", err)
		}
	}
	return lib, nil
}

// librettoInstance: one Libretto per source, therefore one store.Form,
// therefore one writer on that stump's channel.
func (b *XwalBackend) librettoInstance(sourceFormID string) (*Libretto, error) {
	key := strings.TrimPrefix(sourceFormID, "@")
	for {
		b.mu.Lock()
		delete(b.idleLibrettos, key)
		if l := b.librettos[key]; l != nil {
			b.mu.Unlock()
			return l, nil
		}
		if o := b.opening[key]; o != nil {
			b.mu.Unlock()
			<-o.done
			if o.lib == nil && o.err == nil {
				continue
			}
			return o.lib, o.err
		}
		o := &librettoOpening{done: make(chan struct{})}
		if b.opening == nil {
			b.opening = map[string]*librettoOpening{}
		}
		b.opening[key] = o
		b.mu.Unlock()
		o.err = errLibrettoOpenPanicked
		defer b.settleOpening(key, o)

		o.lib, o.err = openLibretto(b.store, sourceFormID)
		return o.lib, o.err
	}
}

var errLibrettoOpenPanicked = errors.New("libretto: opening it panicked")

func (b *XwalBackend) settleOpening(key string, o *librettoOpening) {
	b.mu.Lock()
	delete(b.opening, key)
	if o.err == nil {
		if b.librettos == nil {
			b.librettos = map[string]*Libretto{}
		}
		b.librettos[key] = o.lib
	}
	b.mu.Unlock()
	close(o.done)
}

var openLibretto = OpenLibretto

type librettoOpening struct {
	done chan struct{}
	lib  *Libretto
	err  error
}

// LibrettoStats: a fold is a goroutine and a subscription, so this is the one
// number that says whether studying is costing anything.
func (b *XwalBackend) LibrettoStats() (open, observers int) {
	b.mu.Lock()
	all := make([]*Libretto, 0, len(b.librettos))
	for _, l := range b.librettos {
		all = append(all, l)
	}
	b.mu.Unlock()
	for _, l := range all {
		open++
		observers += l.Refs()
	}
	return open, observers
}

func (b *XwalBackend) attach(lib *Libretto, sourceFormID string) error {
	src, err := b.form(sourceFormID)
	if errors.Is(err, xwal.ErrUnknownTrunk) {
		return lib.markSourceGone()
	}
	if err != nil {
		return err
	}
	return lib.Follow(src)
}

// A verb never tears a libretto down when its count reaches zero: SweepLibrettos
// collects it a full sweep later, and closeLibrettos runs when the backend closes.
func (b *XwalBackend) closeLibrettos() {
	b.mu.Lock()
	all := b.librettos
	b.librettos = nil
	b.mu.Unlock()
	for _, lib := range all {
		lib.Close()
	}
}

// closeLibretto: shutdown and test teardown only; the verbs must not do this.
func (b *XwalBackend) closeLibretto(source string) {
	source = strings.TrimPrefix(source, "@")
	b.mu.Lock()
	lib := b.librettos[source]
	delete(b.librettos, source)
	b.mu.Unlock()
	if lib != nil {
		lib.Close()
	}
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
