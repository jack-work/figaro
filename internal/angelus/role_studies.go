package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
)

func (h *handlers) holderMayRead(holder string, d form.DeclaredStudy) string {
	if h.studiesAFigaro(d.Form) {
		return fmt.Sprintf("%s is a figaro, and only the owner studies a figaro", d.Form)
	}
	p := h.angelus.Policies
	if p == nil {
		return ""
	}
	all, globs := p.Figaro(holder).KeyGlobs(jkauthz.Subject{}, rpc.VerbRead, authz.Aria(d.Form))
	if all {
		return ""
	}
	if len(globs) == 0 {
		return fmt.Sprintf("%s may not read %s", holder, d.Form)
	}
	if d.Whole {
		return fmt.Sprintf("%s may read only %s on %s, and the role declares the whole form", holder, strings.Join(globs, ", "), d.Form)
	}
	for _, k := range d.Keys {
		if !readCovers(globs, k) {
			return fmt.Sprintf("%s may not read %s on %s; its scopes reach %s", holder, k, d.Form, strings.Join(globs, ", "))
		}
	}
	return ""
}

func (h *handlers) applyRoleStudies(ctx context.Context, role, holder string) (applied, warnings []string) {
	applied, warnings, _ = h.applyRoleStudiesOnce(ctx, role, holder)
	return applied, warnings
}

func (h *handlers) applyRoleStudiesOnce(ctx context.Context, role, holder string) (applied, warnings, going []string) {
	rsnap, err := h.angelus.Backend.FormState(role)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}, nil
	}
	declared, err := form.DeclaredStudies(rsnap)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}, nil
	}
	if len(declared) == 0 {
		return nil, nil, nil
	}
	hsnap, err := h.angelus.Backend.FormState(holder)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied to %s: %v", role, holder, err)}, nil
	}
	held := form.Studies(hsnap)
	var take []store.StudySpec
	var fresh []string
	for _, d := range declared {
		if why := h.holderMayRead(holder, d); why != "" {
			if p := h.angelus.Policies; p != nil && !p.Enforces(authz.KeyGrants) {
				p.WouldRefuse(authz.KeyGrants, fmt.Sprintf("%s's declared study of %s: %s", role, d.Form, why))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s declares a study of %s that %s did not take: %s", role, d.Form, holder, why))
				continue
			}
		}
		if err := store.RequireStudyTarget(h.angelus.Backend, holder, d.Form); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s declares a study of %s that %s did not take: %v", role, d.Form, holder, err))
			continue
		}
		had := slices.Contains(held, d.Form)
		if had && covers(form.StudyGlobs(hsnap, d.Form), form.StudyGlobsFor(d.Keys)) {
			continue
		}
		take = append(take, store.StudySpec{Form: d.Form, Keys: d.Keys})
		if !had {
			fresh = append(fresh, d.Form)
		}
	}
	if len(take) == 0 {
		return nil, warnings, nil
	}
	if err := h.studyManyAsHolder(holder, take); err != nil {
		var sg *store.SourceGoingError
		if errors.As(err, &sg) {
			going = sg.Forms
		}
		after, rerr := h.angelus.Backend.FormState(holder)
		var left []string
		for _, s := range take {
			if rerr != nil || !covers(form.StudyGlobs(after, s.Form), form.StudyGlobsFor(s.Keys)) {
				left = append(left, s.Form)
			}
		}
		warnings = append(warnings, fmt.Sprintf("%s declares studies of %s that %s did not take: %v", role, strings.Join(left, ", "), holder, err))
		if rerr != nil {
			return nil, warnings, going
		}
		now := form.Studies(after)
		fresh = slices.DeleteFunc(fresh, func(f string) bool { return !slices.Contains(now, f) })
	}
	return fresh, warnings, going
}

type studiesMany interface {
	StudyMany(studies []store.StudySpec) ([]string, error)
}

type storeStudiesMany interface {
	StudyForms(observerID string, studies []store.StudySpec) (store.StudyDecl, error)
}

func (h *handlers) studyManyAsHolder(holder string, take []store.StudySpec) error {
	if hb := h.angelus.Hubs.get(holder); hb != nil {
		if agent, ok := hb.boundAgent().(studiesMany); ok {
			_, err := agent.StudyMany(take)
			return err
		}
	}
	sb, ok := h.angelus.Backend.(storeStudiesMany)
	if !ok {
		return fmt.Errorf("study: this backend cannot study")
	}
	decl, err := sb.StudyForms(holder, take)
	if decl.Changed {
		h.angelus.Backend.SetObservedForms(holder, decl.Studies)
		for _, s := range take {
			if slices.Contains(decl.Studies, s.Form) {
				h.markStudyForHub(holder, s.Form, true)
			}
		}
	}
	return err
}

func covers(have, want []string) bool {
	if slices.Contains(have, form.WholeFormGlob) {
		return true
	}
	for _, g := range want {
		if !slices.Contains(have, g) {
			return false
		}
	}
	return true
}

func (h *handlers) castRoleStudies(ctx context.Context, holder string, res any) any {
	raw, err := json.Marshal(res)
	if err != nil {
		return res
	}
	var cast rpc.CastResponse
	if json.Unmarshal(raw, &cast) != nil || cast.RoleID == "" || !cast.Patched {
		return res
	}
	h.dropSeenUnresolved(cast.RoleID, holder)
	applied, warnings, going := h.applyRoleStudiesOnce(ctx, cast.RoleID, holder)
	if len(going) > 0 {
		h.holdStudiesUntilSettled(cast.RoleID, holder, going)
	}
	cast.RoleStudies = append(cast.RoleStudies, applied...)
	cast.Warnings = append(cast.Warnings, warnings...)
	return cast
}

type pendingStudies interface {
	MarkRoleStudyPending(holder, role, source string) error
	ClearRoleStudyPending(holder, source string) error
	SetRoleStudyUnresolved(holder, source, why string) error
	ClearRoleStudyUnresolved(holder, source string) error
	RoleStudiesPending(source string) ([]store.PendingStudy, error)
}

const pendingIndexRoot = "pending"

func (h *handlers) pendingBackend() (pendingStudies, bool) {
	p, ok := h.angelus.Backend.(pendingStudies)
	return p, ok
}

func (h *handlers) indexPending(source, holder, role string, set bool) {
	if h.studyPendingIndex == nil {
		return
	}
	path := pendingIndexRoot + "." + source + "." + holder
	var patch form.Patch
	if set {
		raw, _ := json.Marshal(role)
		patch = form.Build(form.Snapshot{}, map[string]json.RawMessage{path: raw}, nil)
	} else {
		patch = form.Build(form.Snapshot{}, nil, []string{path})
	}
	_, _, _ = h.studyPendingIndex.ApplyEffect(patch, 0)
}

func (h *handlers) pendingOn(source string) []store.PendingStudy {
	if h.studyPendingIndex == nil {
		return nil
	}
	snap, _ := h.studyPendingIndex.Snapshot()
	raw, ok := snap.Get(pendingIndexRoot + "." + source)
	if !ok {
		return nil
	}
	var holders map[string]string
	if json.Unmarshal(raw, &holders) != nil {
		return nil
	}
	var out []store.PendingStudy
	for holder, role := range holders {
		out = append(out, store.PendingStudy{Holder: holder, Role: role, Form: source})
	}
	return out
}

func (h *handlers) holdStudiesUntilSettled(role, holder string, forms []string) {
	p, ok := h.pendingBackend()
	if !ok {
		return
	}
	for _, f := range forms {
		if err := p.MarkRoleStudyPending(holder, role, f); err != nil {
			slog.Warn("role studies: could not record a study waiting for a form to settle", "role", role, "holder", holder, "form", f, "err", err)
			continue
		}
		h.indexPending(f, holder, role, true)
		if sb, ok := h.angelus.Backend.(interface{ SourceGoing(string) bool }); ok && !sb.SourceGoing(f) {
			h.reapplyPending(f)
		}
	}
}

func (h *handlers) reapplyPending(source string) {
	waiting := h.pendingOn(source)
	if source != "" && len(waiting) == 0 {
		return
	}
	p, ok := h.pendingBackend()
	if !ok {
		return
	}
	if source == "" {
		listed, err := p.RoleStudiesPending("")
		if err != nil {
			return
		}
		for _, w := range listed {
			h.indexPending(w.Form, w.Holder, w.Role, true)
		}
		waiting = listed
	}
	for _, w := range waiting {
		applied, warnings, going := h.applyRoleStudiesOnce(context.Background(), w.Role, w.Holder)
		if slices.Contains(going, w.Form) {
			continue
		}
		var unresolved []string
		for _, text := range warnings {
			if strings.Contains(text, w.Form) {
				unresolved = append(unresolved, text)
			}
		}
		if len(unresolved) > 0 {
			if err := p.SetRoleStudyUnresolved(w.Holder, w.Form, strings.Join(unresolved, "; ")); err != nil {
				slog.Warn("role studies: could not tell the holder a study stayed unresolved", "holder", w.Holder, "form", w.Form, "err", err)
			}
		}
		if err := p.ClearRoleStudyPending(w.Holder, w.Form); err != nil {
			continue
		}
		h.indexPending(w.Form, w.Holder, w.Role, false)
		for _, text := range warnings {
			slog.Warn("role studies after the going settled: "+text, "role", w.Role, "holder", w.Holder)
		}
		if hook := h.studyReapplied; hook != nil {
			hook(w.Role, w.Holder, applied, warnings)
		}
	}
}

func (h *handlers) reapplyStudiesWhenGoingClears() {
	b, ok := h.angelus.Backend.(interface{ SetGoingCleared(func(string)) })
	if !ok {
		return
	}
	h.studyPendingIndex = store.NewMemForm()
	b.SetGoingCleared(h.reapplyPending)
}

func (h *Handlers) ResumePendingStudies() {
	if h.h.studyPendingIndex == nil {
		return
	}
	go h.h.reapplyPending("")
}

func (h *handlers) dropSeenUnresolved(role, holder string) {
	p, ok := h.pendingBackend()
	if !ok {
		return
	}
	rsnap, err := h.angelus.Backend.FormState(role)
	if err != nil {
		return
	}
	declared, err := form.DeclaredStudies(rsnap)
	if err != nil {
		return
	}
	hsnap, err := h.angelus.Backend.FormState(holder)
	if err != nil {
		return
	}
	raw, has := hsnap.Get(form.RoleUnresolvedStudyKey)
	if !has {
		return
	}
	var seen map[string]json.RawMessage
	if json.Unmarshal(raw, &seen) != nil {
		return
	}
	for _, d := range declared {
		if _, ok := seen[d.Form]; ok {
			if err := p.ClearRoleStudyUnresolved(holder, d.Form); err != nil {
				slog.Warn("role studies: could not drop an unresolved study the holder has seen", "holder", holder, "form", d.Form, "err", err)
			}
		}
	}
}
