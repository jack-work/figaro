package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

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

func (h *handlers) applyRoleStudiesOnce(ctx context.Context, role, holder string) (applied, warnings []string, going bool) {
	rsnap, err := h.angelus.Backend.FormState(role)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}, false
	}
	declared, err := form.DeclaredStudies(rsnap)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}, false
	}
	if len(declared) == 0 {
		return nil, nil, false
	}
	hsnap, err := h.angelus.Backend.FormState(holder)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied to %s: %v", role, holder, err)}, false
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
		return nil, warnings, false
	}
	if err := h.studyManyAsHolder(holder, take); err != nil {
		going = errors.Is(err, store.ErrSourceGoing)
		names := make([]string, len(take))
		for i, s := range take {
			names[i] = s.Form
		}
		warnings = append(warnings, fmt.Sprintf("%s declares studies of %s that %s did not take: %v", role, strings.Join(names, ", "), holder, err))
		after, rerr := h.angelus.Backend.FormState(holder)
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
	if err != nil {
		return err
	}
	if decl.Changed {
		h.angelus.Backend.SetObservedForms(holder, decl.Studies)
		for _, s := range take {
			h.markStudyForHub(holder, s.Form, true)
		}
	}
	return nil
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
	applied, warnings := h.applyRoleStudies(ctx, cast.RoleID, holder)
	cast.RoleStudies = append(cast.RoleStudies, applied...)
	cast.Warnings = append(cast.Warnings, warnings...)
	return cast
}

var studyRetryDelays = []time.Duration{250 * time.Millisecond, time.Second, 4 * time.Second, 16 * time.Second}

func (h *handlers) reapplyRoleStudies(role, holder string, attempt int) {
	delays := h.studyRetryDelays
	if delays == nil {
		delays = studyRetryDelays
	}
	if attempt >= len(delays) {
		slog.Warn("role studies: a declared form was still being deleted or moved after every retry", "role", role, "holder", holder)
		return
	}
	time.AfterFunc(delays[attempt], func() {
		applied, warnings, going := h.applyRoleStudiesOnce(context.Background(), role, holder)
		if hook := h.studyRetried; hook != nil {
			hook(role, holder, applied, warnings, going)
		}
		if going {
			h.reapplyRoleStudies(role, holder, attempt+1)
			return
		}
		for _, w := range warnings {
			slog.Warn("role studies after the going settled: "+w, "role", role, "holder", holder)
		}
	})
}
