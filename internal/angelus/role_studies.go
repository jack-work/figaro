package angelus

import (
	"context"
	"encoding/json"
	"fmt"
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

func (h *handlers) studyAsHolder(ctx context.Context, holder, formID string, keys []string) error {
	params, err := json.Marshal(rpc.StudyRequest{FormID: formID, Keys: keys})
	if err != nil {
		return err
	}
	if params, err = rpc.WithAria(params, holder); err != nil {
		return err
	}
	_, err = h.hubFor(holder).route(ctx, rpc.MethodStudy, params)
	return err
}

func (h *handlers) applyRoleStudies(ctx context.Context, role, holder string) (applied, warnings []string) {
	rsnap, err := h.angelus.Backend.FormState(role)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}
	}
	declared, err := form.DeclaredStudies(rsnap)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s's declared studies were not applied: %v", role, err)}
	}
	for _, d := range declared {
		if why := h.holderMayRead(holder, d); why != "" {
			if p := h.angelus.Policies; p != nil && !p.Enforces(authz.KeyGrants) {
				p.WouldRefuse(authz.KeyGrants, fmt.Sprintf("%s's declared study of %s: %s", role, d.Form, why))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s declares a study of %s that %s did not take: %s", role, d.Form, holder, why))
				continue
			}
		}
		added, err := h.applyOneRoleStudy(ctx, holder, d)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s declares a study of %s that %s did not take: %v", role, d.Form, holder, err))
			continue
		}
		if added {
			applied = append(applied, d.Form)
		}
	}
	return applied, warnings
}

func (h *handlers) applyOneRoleStudy(ctx context.Context, holder string, d form.DeclaredStudy) (added bool, err error) {
	if err := store.RequireStudyTarget(h.angelus.Backend, holder, d.Form); err != nil {
		return false, err
	}
	hsnap, err := h.angelus.Backend.FormState(holder)
	if err != nil {
		return false, err
	}
	held := slices.Contains(form.Studies(hsnap), d.Form)
	if held && covers(form.StudyGlobs(hsnap, d.Form), form.StudyGlobsFor(d.Keys)) {
		return false, nil
	}
	if err := h.studyAsHolder(ctx, holder, d.Form, d.Keys); err != nil {
		return false, err
	}
	return !held, nil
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
