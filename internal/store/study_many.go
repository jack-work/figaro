package store

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type StudySpec struct {
	Form string
	Keys []string
}

func (b *XwalBackend) StudyForms(observerID string, studies []StudySpec) (StudyDecl, error) {
	set := map[string]json.RawMessage{}
	from := make([]uint64, len(studies))
	for i, s := range studies {
		globs := form.StudyGlobsFor(s.Keys)
		for _, g := range globs {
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
		set[form.StudyPath(s.Form)] = json.RawMessage("true")
		for _, g := range globs {
			set[form.StudyGlobPath(s.Form, g)] = json.RawMessage("true")
		}
	}
	decl, err := b.declareStudyPaths(observerID, form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		return StudyDecl{}, err
	}
	var gone, going []string
	for i, s := range studies {
		if _, err := b.retainStudy(s.Form, observerID, from[i]); err != nil {
			slog.Warn("study: declared but not indexed; the next sweep indexes it",
				"aria", observerID, "form", s.Form, "err", err)
		}
		if hook := b.studyLanded; hook != nil {
			hook(observerID, s.Form)
		}
		if b.goneOrGoing(s.Form) {
			b.withdrawStudy(observerID, s.Form)
			if b.goingNow(s.Form) {
				going = append(going, s.Form)
			} else {
				gone = append(gone, s.Form)
			}
		}
	}
	if len(gone)+len(going) > 0 {
		at, err := b.FormAt(observerID)
		if err == nil {
			decl.Studies = studiesOf(at.Snapshot)
		}
		if len(going) > 0 {
			err := fmt.Errorf("%w: %s", ErrSourceGoing, strings.Join(going, ", "))
			if len(gone) > 0 {
				err = fmt.Errorf("%w; %s: no such form", err, strings.Join(gone, ", "))
			}
			return decl, err
		}
		return decl, fmt.Errorf("%s: no such form", strings.Join(gone, ", "))
	}
	return decl, nil
}
