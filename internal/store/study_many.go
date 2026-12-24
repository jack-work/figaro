package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type StudySpec struct {
	Form string
	Keys []string
}

func (b *XwalBackend) StudyForms(observerID string, studies []StudySpec) (StudyDecl, error) {
	if _, err := b.studiesOfBoundForm(observerID); err != nil {
		return StudyDecl{}, fmt.Errorf("study: %s: %w", observerID, err)
	}
	from := make([]uint64, len(studies))
	globs := make([][]string, len(studies))
	for i, s := range studies {
		globs[i] = form.StudyGlobsFor(s.Keys)
		for _, g := range globs[i] {
			if slices.Contains(strings.Split(g, "."), "$") {
				return StudyDecl{}, fmt.Errorf("study %s: %q: '$' is not a glob segment", s.Form, g)
			}
		}
		if b.Buried(s.Form) {
			return StudyDecl{}, fmt.Errorf("%s: no such form", s.Form)
		}
		if err := checkIndexIDs(s.Form, observerID); err != nil {
			return StudyDecl{}, err
		}
		src, err := b.FormAt(s.Form)
		if err != nil {
			return StudyDecl{}, fmt.Errorf("%s: no such form: %w", s.Form, err)
		}
		from[i] = src.Version
	}
	asked := make([]*pendingRetain, len(studies))
	for i, s := range studies {
		asked[i] = b.submitRetain(s.Form, observerID, from[i])
	}
	var left studiesLeft
	var taken, added []string
	set := map[string]json.RawMessage{}
	for i, s := range studies {
		fresh, err := asked[i].await()
		if err != nil {
			left.refused(s.Form, b.goingNow(s.Form), err)
			continue
		}
		if fresh {
			added = append(added, s.Form)
		}
		taken = append(taken, s.Form)
		set[form.StudyPath(s.Form)] = json.RawMessage("true")
		for _, g := range globs[i] {
			set[form.StudyGlobPath(s.Form, g)] = json.RawMessage("true")
		}
	}
	if hook := b.studyRegistered; hook != nil {
		for _, source := range taken {
			hook(observerID, source)
		}
	}
	decl, err := b.declareStudyPaths(observerID, form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		for _, source := range added {
			b.unregisterUndeclared(source, observerID)
		}
		return StudyDecl{}, err
	}
	for i, s := range studies {
		if !slices.Contains(taken, s.Form) {
			continue
		}
		b.registerAgainIfDropped(s.Form, observerID, from[i])
		if hook := b.studyLanded; hook != nil {
			hook(observerID, s.Form)
		}
		if b.goneOrGoing(s.Form) {
			b.withdrawStudy(observerID, s.Form)
			left.refused(s.Form, b.goingNow(s.Form), ErrFormSealed)
		}
	}
	if left.none() {
		return decl, nil
	}
	if now, err := b.declaredNow(observerID); err == nil {
		now.Changed = decl.Changed
		decl = now
	}
	return decl, left.err()
}

type studiesLeft struct {
	going, gone []string
	failed      []error
}

func (l *studiesLeft) refused(source string, going bool, err error) {
	switch {
	case !errors.Is(err, ErrFormSealed):
		l.failed = append(l.failed, fmt.Errorf("%s: %w", source, err))
	case going:
		l.going = append(l.going, source)
	default:
		l.gone = append(l.gone, source)
	}
}

func (l *studiesLeft) none() bool { return len(l.going)+len(l.gone)+len(l.failed) == 0 }

func (l *studiesLeft) err() error {
	var errs []error
	if len(l.going) > 0 {
		errs = append(errs, &SourceGoingError{Forms: l.going})
	}
	if len(l.gone) > 0 {
		errs = append(errs, fmt.Errorf("%s: no such form", strings.Join(l.gone, ", ")))
	}
	errs = append(errs, l.failed...)
	all := errs[0]
	for _, err := range errs[1:] {
		all = fmt.Errorf("%w; %w", all, err)
	}
	return all
}
