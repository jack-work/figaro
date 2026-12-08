package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/jkauthz"
)

func (h *handlers) grantSandbox(ctx context.Context, snap form.Snapshot) (form.Patch, error) {
	policies := h.angelus.Policies
	if policies == nil {
		return form.Patch{}, nil
	}
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return form.Patch{}, err
	}
	figaro := authz.FigaroOf(ctx)
	kind := ""
	if s := snap.Lookup("system.sandbox"); s != nil {
		kind = *s
	}
	if d := policies.AllowFigaro(sub, figaro, rpc.VerbUse, authz.Sandbox(kind)); !d.Allowed {
		if who, delegated := delegatedVia(ctx); delegated && sandboxName(kind) != "local" {
			loaded, _ := h.settings()
			source := "its outfit names"
			if loaded != nil && loaded.DefaultSandbox() == kind {
				source = "this daemon's default sandbox is"
			}
			return form.Patch{}, fmt.Errorf("sandbox %q: %s and may use only the local sandbox, but %s %q", sandboxName(kind), who, source, sandboxName(kind))
		}
		home, ok := homeSandbox(sub.Principal)
		if !ok || sandboxName(home) == "local" {
			return form.Patch{}, fmt.Errorf("sandbox %q: %s", sandboxName(kind), d.Reason())
		}
		pin, _ := json.Marshal(home)
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": pin}, nil), nil
	}
	return form.Patch{}, nil
}

func homeSandbox(p jkauthz.Principal) (string, bool) {
	if name, ok := authz.BoxOf(p); ok {
		return name, true
	}
	if p.Kind != jkauthz.KindSandbox || p.Node != "" || strings.Contains(p.ID, "@") {
		return "", false
	}
	return p.ID, true
}

func sandboxName(kind string) string {
	if kind == "" {
		return "local"
	}
	return kind
}

func (h *handlers) grantSandboxOn(ctx context.Context, id, pinned string) error {
	if pinned != "" {
		if err := h.holdsUseOn(ctx, pinned); err != nil {
			return err
		}
		return h.pinSandbox(id, pinned)
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return err
	}
	if snap, err = h.bornInTheDefaultBox(id, snap); err != nil {
		return err
	}
	if h.angelus.Policies == nil {
		return nil
	}
	pin, err := h.grantSandbox(ctx, snap)
	if err != nil {
		return err
	}
	if pin.IsIdentity() {
		return nil
	}
	_, err = h.angelus.Backend.ApplyFormPrivileged(id, pin)
	return err
}

func (h *handlers) bornInTheDefaultBox(id string, snap form.Snapshot) (form.Snapshot, error) {
	if s := snap.Lookup("system.sandbox"); s != nil && *s != "" {
		return snap, nil
	}
	loaded, _ := h.settings()
	box := loaded.DefaultSandbox()
	if box == "" {
		return snap, nil
	}
	raw, _ := json.Marshal(box)
	pin := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": raw}, nil)
	if _, err := h.angelus.Backend.ApplyFormPrivileged(id, pin); err != nil {
		return snap, err
	}
	return snap.Apply(pin), nil
}

func (h *handlers) discardBirth(id string) error {
	if id == "" {
		return nil
	}
	err := h.RemoveAria(id, false)
	if err != nil {
		slog.Error("a refused birth left its aria behind", "aria", id, "err", err)
	}
	return err
}

func patchReaches(p form.Patch, key string) bool {
	for _, e := range p.Entries() {
		if e.Key == "" || e.Key == key || strings.HasPrefix(key, e.Key+".") || strings.HasPrefix(e.Key, key+".") {
			return true
		}
	}
	return false
}

func patchMayChange(p form.Patch, keys ...string) bool {
	if p.Scalar != nil || p.List != nil {
		return true
	}
	return slices.ContainsFunc(keys, func(k string) bool { return patchReaches(p, k) })
}

func patchTouches(p form.Patch, key string) bool {
	for _, e := range p.Entries() {
		if e.Key == key {
			return true
		}
	}
	return false
}

func (h *handlers) reloadPolicy() error {
	p := h.angelus.Policies
	if p == nil {
		return nil
	}
	loaded, _ := h.settings()
	p.SetBoxes(loaded.DooredBoxes())
	p.SetBoxesRequiringClaim(loaded.BoxesRequiringClaim())
	p.SetEnforcement(authz.EnforcementOf(loaded.Config.Authz))
	if err := p.Reload(loaded.PolicyPath()); err != nil {
		slog.Error("authz: policy reload failed; the previous policy stays in force", "err", err)
		return err
	}
	slog.Info("authz: policy reloaded", "path", loaded.PolicyPath())
	return h.reloadStaticTroupePolicy(loaded)
}

func (h *handlers) reloadStaticTroupePolicy(loaded *config.Loaded) error {
	if _, ledger := h.angelus.Peers.(*peer.Ledger); ledger {
		return nil
	}
	path, err := loaded.StaticTroupePolicy()
	if err != nil || path == "" {
		return err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("troupe.policy: %w", err)
	}
	if err := h.angelus.ApplyTroupeDocument(h.angelus.Policies.TroupeName(), body, loaded.Config.Authz.TakesTroupeIssuers()); err != nil {
		slog.Error("troupe policy: it grants nothing until it loads", "path", path, "err", err)
		return err
	}
	slog.Info("troupe policy reloaded", "path", path)
	return nil
}

func (h *handlers) policy() authz.Policy {
	if h.angelus.Policies == nil {
		return authz.LocalOrOwner(h.angelus.owner())
	}
	return authz.Enforce(h.angelus.Policies)
}

func (a *Angelus) owner() jkauthz.Principal {
	if !a.Owner.IsZero() {
		return a.Owner
	}
	if a.Peercred == nil {
		return jkauthz.Principal{}
	}
	return a.Peercred.Self()
}

func (h *handlers) passesUnpoliced(ctx context.Context, sub jkauthz.Subject) bool {
	return authz.PassesUnpoliced(authz.DoorOf(ctx), h.angelus.owner(), sub)
}

func (h *handlers) allowed(ctx context.Context, verb rpc.Verb, res authz.Resource) error {
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return err
	}
	p := h.angelus.Policies
	if p == nil {
		if h.passesUnpoliced(ctx, sub) {
			return nil
		}
		return fmt.Errorf("%s on %s: no policy is loaded, so the %s door passes only the owner", verb, res, authz.DoorOf(ctx))
	}
	if d := p.AllowFigaro(sub, authz.FigaroOf(ctx), verb, res); !d.Allowed {
		return fmt.Errorf("%s on %s: %s", verb, res, d.Reason())
	}
	return nil
}

func (h *handlers) figaroGrant(ctx context.Context, verb rpc.Verb, res authz.Resource, ok func(authz.FigaroView, jkauthz.Subject) bool, why string) error {
	f, p := authz.FigaroOf(ctx), h.angelus.Policies
	if f == "" || p == nil {
		return nil
	}
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return err
	}
	if !ok(p.Figaro(f), sub) {
		return fmt.Errorf("%s on %s: figaro %s %s", verb, res, f, why)
	}
	return nil
}

func (h *handlers) checkAriaMethod(ctx context.Context, method, id string, params json.RawMessage) error {
	keyed := func(err error) error { return h.shadowKeyGrants(ctx, err) }
	switch method {
	case rpc.MethodDrop:
		return keyed(h.figaroGrant(ctx, rpc.VerbSet, authz.Aria(id), func(v authz.FigaroView, s jkauthz.Subject) bool {
			return v.AllowWhole(s, rpc.VerbSet, authz.Aria(id))
		}, "holds only keyed set there, and a drop writes the observer's studies"))
	case rpc.MethodStudy:
		if err := keyed(h.figaroGrant(ctx, rpc.VerbSet, authz.Aria(id), func(v authz.FigaroView, s jkauthz.Subject) bool {
			return v.AllowWhole(s, rpc.VerbSet, authz.Aria(id))
		}, "holds only keyed set there, and a study writes the observer's studies")); err != nil {
			return err
		}
		var req rpc.StudyRequest
		if json.Unmarshal(params, &req) == nil && req.FormID != "" {
			if h.allowed(ctx, rpc.VerbRead, authz.Aria(req.FormID)) != nil {
				if err := keyed(h.studiesOnlyReadableKeys(ctx, req)); err != nil {
					return err
				}
			}
			if h.studiesAFigaro(req.FormID) && !h.callerIsOwner(ctx) {
				return authz.NotFound(method, req.FormID)
			}
		}
	case rpc.MethodCast:
		var req rpc.CastRequest
		if json.Unmarshal(params, &req) != nil {
			break
		}
		if req.FormID == "" {
			return keyed(h.allowed(ctx, rpc.VerbCreate, authz.Daemon))
		}
		if err := h.allowed(ctx, rpc.VerbSet, authz.Aria(req.FormID)); err != nil {
			return err
		}
		if err := keyed(h.figaroGrant(ctx, rpc.VerbSet, authz.Aria(req.FormID), func(v authz.FigaroView, s jkauthz.Subject) bool {
			return v.AllowsKey(s, rpc.VerbSet, authz.Aria(req.FormID), "target-aria")
		}, "may not set target-aria there, which a cast writes")); err != nil {
			return err
		}
		return h.refuseCastWithoutGrant(ctx, req.FormID)
	case rpc.MethodSet:
		var req rpc.SetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return err
		}
		return h.checkFormWrite(ctx, id, req.Patch)
	case rpc.MethodQua:
		var req rpc.QuaRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return err
		}
		if req.Form != nil && req.Form.Patch != nil {
			return h.checkFormWrite(ctx, id, *req.Form.Patch)
		}
	}
	return nil
}

func (h *handlers) checkFormWrite(ctx context.Context, id string, patch form.Patch) error {
	if h.angelus.Policies == nil {
		return nil
	}
	if !patchMayChange(patch, "system.cwd", "system.sandbox", "target-aria") {
		return nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return err
	}
	after := snap.Apply(patch)
	if err := h.refuseRoleOutOfBox(after); err != nil {
		return err
	}
	if !keyChanged(snap, after, "system.cwd") && !keyChanged(snap, after, "system.sandbox") {
		return nil
	}
	pin, err := h.grantSandbox(ctx, after)
	if err != nil {
		return err
	}
	if !pin.IsIdentity() {
		return fmt.Errorf("a sandbox may run an aria only in a sandbox it holds use on")
	}
	return nil
}

func (h *handlers) refuseUnheldSandbox(ctx context.Context, patch *form.Patch) error {
	if patch == nil || !patchMayChange(*patch, "system.sandbox") {
		return nil
	}
	born := form.Snapshot{}.Apply(*patch)
	if !keyChanged(form.Snapshot{}, born, "system.sandbox") {
		return nil
	}
	pin, err := h.grantSandbox(ctx, born)
	if err != nil {
		return err
	}
	if !pin.IsIdentity() {
		return fmt.Errorf("a sandbox may run an aria only in a sandbox it holds use on")
	}
	return nil
}

type unreadableRows struct {
	count int
	why   string
}

func (h *handlers) readable(ctx context.Context, rows []rpc.FigaroInfoResponse) ([]rpc.FigaroInfoResponse, unreadableRows, map[string]bool) {
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return nil, unreadableRows{}, nil
	}
	if h.angelus.Policies == nil {
		if h.passesUnpoliced(ctx, sub) {
			return rows, unreadableRows{}, nil
		}
		return nil, unreadableRows{}, nil
	}
	return readableIn(h.angelus.Policies.Figaro(authz.FigaroOf(ctx)), sub, rows)
}

func readableIn(view authz.FigaroView, sub jkauthz.Subject, rows []rpc.FigaroInfoResponse) ([]rpc.FigaroInfoResponse, unreadableRows, map[string]bool) {
	out := rows[:0]
	var refused unreadableRows
	var listedOnly map[string]bool
	for _, r := range rows {
		d := view.Allow(sub, rpc.VerbRead, authz.Aria(r.ID))
		switch {
		case d.Allowed:
			out = append(out, r)
		case view.Allow(sub, rpc.VerbList, authz.Aria(r.ID)).Allowed:
			if listedOnly == nil {
				listedOnly = map[string]bool{}
			}
			listedOnly[r.ID] = true
			out = append(out, r)
		case d.Unreadable():
			refused.count++
			refused.why = d.Reason()
		}
	}
	return out, refused, listedOnly
}

func (h *handlers) takenWith(id string) []string {
	if h.angelus.Policies == nil {
		return nil
	}
	seen := map[string]bool{id: true}
	var out []string
	add := func(ids []string) {
		for _, n := range ids {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	add(h.subtree(id))
	if rk, ok := h.angelus.Backend.(killReaper); ok {
		add(rk.DeleteSet(id))
	}
	return out
}

func (h *handlers) subtree(id string) []string {
	if h.angelus.Backend == nil {
		return nil
	}
	children := map[string][]string{}
	for _, n := range h.angelus.Backend.Nodes() {
		children[n.Parent] = append(children[n.Parent], n.ID)
	}
	var out []string
	queue := children[id]
	seen := map[string]bool{id: true}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		queue = append(queue, children[n]...)
	}
	return out
}

func (h *handlers) studiesAFigaro(id string) bool {
	b := h.angelus.Backend
	if b == nil {
		return false
	}
	n, ok := b.Node(id)
	return ok && n.Kind != "form"
}

func (h *handlers) studiesOnlyReadableKeys(ctx context.Context, req rpc.StudyRequest) error {
	p, f := h.angelus.Policies, authz.FigaroOf(ctx)
	sub, err := authz.SubjectOf(ctx)
	if p == nil || f == "" || err != nil {
		return authz.NotFound(rpc.MethodStudy, req.FormID)
	}
	all, globs := p.Figaro(f).KeyGlobs(sub, rpc.VerbRead, authz.Aria(req.FormID))
	if all || len(globs) == 0 {
		return authz.NotFound(rpc.MethodStudy, req.FormID)
	}
	if len(req.Keys) == 0 {
		return fmt.Errorf("study %s: figaro %s may read only %s there; study with --keys naming them", req.FormID, f, strings.Join(globs, ", "))
	}
	for _, k := range req.Keys {
		if !readCovers(globs, k) {
			return fmt.Errorf("study %s: figaro %s may not read %s there; its scopes reach %s", req.FormID, f, k, strings.Join(globs, ", "))
		}
	}
	return nil
}

func readCovers(globs []string, key string) bool {
	return slices.ContainsFunc(globs, func(g string) bool { return authz.GlobCovers(g, key+".**") })
}
