package store

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
)

const (
	targetAriaKey = "target-aria"
	nameKey       = "name"
	sandboxKey    = "system.sandbox"
)

type roleIndex struct {
	byForm map[string]string
	names  map[string]string
	boxes  map[string]string
	ready  bool
}

type FormListing struct {
	Name, Target, Sandbox string
}

func targetOf(patch message.Patch) (target string, spoke bool) {
	return stringKeyOf(patch, targetAriaKey)
}

func (b *XwalBackend) roleNoted(formID, target string) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	if b.roles.byForm == nil {
		b.roles.byForm = map[string]string{}
	}
	if was := b.roles.byForm[formID]; was != target {
		b.store.changes.mark(formID, was, target)
	}
	if target == "" {
		delete(b.roles.byForm, formID)
		return
	}
	b.roles.byForm[formID] = target
}

func (b *XwalBackend) nameNoted(formID, name string) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	noted(&b.roles.names, formID, name)
}

func (b *XwalBackend) boxNoted(formID, box string) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	noted(&b.roles.boxes, formID, box)
}

func noted(m *map[string]string, id, v string) {
	if v == "" {
		delete(*m, id)
		return
	}
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[id] = v
}

func (b *XwalBackend) roleCommitted(formID string, patch message.Patch, after form.Snapshot) {
	target := listedValue(after, targetAriaKey)
	if reaches(patch, targetAriaKey) {
		b.rolesMu.Lock()
		was := b.roles.byForm[formID]
		b.rolesMu.Unlock()
		b.roleNoted(formID, target)
		b.limitsChanged(formID)
		if _, grants := after.Get(form.PathGrantsKey); grants && was != target {
			b.grantsChanged(was, target)
		}
	}
	if reaches(patch, form.PathGrantsKey) {
		b.grantsChanged(formID, target)
	}
	if reaches(patch, nameKey) {
		b.nameNoted(formID, listedValue(after, nameKey))
	}
	if reaches(patch, sandboxKey) {
		b.boxNoted(formID, listedValue(after, sandboxKey))
	}
}

func reaches(patch message.Patch, key string) bool {
	for {
		if _, ok := patch.Entry(key); ok {
			return true
		}
		i := strings.LastIndexByte(key, '.')
		if i < 0 {
			return false
		}
		key = key[:i]
	}
}

func listedValue(snap form.Snapshot, key string) string {
	raw, ok := snap.Get(key)
	if !ok {
		return ""
	}
	return lifetimeString(raw)
}

func (b *XwalBackend) roleFromState(formID string) {
	snap, err := b.FormState(formID)
	if err != nil {
		return
	}
	target := listedValue(snap, targetAriaKey)
	b.rolesMu.Lock()
	was := b.roles.byForm[formID]
	b.rolesMu.Unlock()
	if _, grants := snap.Get(form.PathGrantsKey); grants && was != target {
		b.grantsChanged(was, target)
	}
	b.roleNoted(formID, target)
	b.nameNoted(formID, listedValue(snap, nameKey))
	b.boxNoted(formID, listedValue(snap, sandboxKey))
}

func (b *XwalBackend) rolesForgotten(ids []string) {
	b.rolesMu.Lock()
	var held []string
	for _, id := range ids {
		if target := b.roles.byForm[id]; target != "" {
			held = append(held, target)
		}
		b.store.changes.mark(b.roles.byForm[id])
		delete(b.roles.byForm, id)
		delete(b.roles.names, id)
		delete(b.roles.boxes, id)
	}
	b.rolesMu.Unlock()
	b.grantsChanged(held...)
}

func (b *XwalBackend) FormsNamed(name string) (roles, forms []string, ready bool) {
	b.rolesMu.Lock()
	var plain []string
	for formID, n := range b.roles.names {
		if n != name {
			continue
		}
		if b.roles.byForm[formID] != "" {
			roles = append(roles, formID)
		} else {
			plain = append(plain, formID)
		}
	}
	ready = b.roles.ready
	b.rolesMu.Unlock()
	for _, id := range plain {
		if kind, ok := b.store.trunks.Kind(id); ok && kind == string(kindForm) {
			forms = append(forms, id)
		}
	}
	sort.Strings(roles)
	sort.Strings(forms)
	return roles, forms, ready
}

func (b *XwalBackend) FormListing(formID string) (l FormListing, ready bool) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	return FormListing{
		Name:    b.roles.names[formID],
		Target:  b.roles.byForm[formID],
		Sandbox: b.roles.boxes[formID],
	}, b.roles.ready
}

func (b *XwalBackend) RoleForms() (map[string]string, bool) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	out := make(map[string]string, len(b.roles.byForm))
	for formID, target := range b.roles.byForm {
		out[formID] = target
	}
	return out, b.roles.ready
}

func (b *XwalBackend) RolesHeldBy(target string) ([]string, bool) {
	b.rolesMu.Lock()
	defer b.rolesMu.Unlock()
	var out []string
	for formID, t := range b.roles.byForm {
		if t == target {
			out = append(out, formID)
		}
	}
	return out, b.roles.ready
}

func (b *XwalBackend) RoleNamesByTarget() map[string][]string {
	type held struct{ form, target, name string }
	b.rolesMu.Lock()
	roles := make([]held, 0, len(b.roles.byForm))
	for formID, target := range b.roles.byForm {
		roles = append(roles, held{formID, target, b.roles.names[formID]})
	}
	b.rolesMu.Unlock()
	out := map[string][]string{}
	for _, r := range roles {
		address := "@" + r.name
		if r.name == "" {
			address = unnamedRoleAddress(r.form, b.MatchID)
		}
		out[r.target] = append(out[r.target], address)
	}
	for target, names := range out {
		sort.Strings(names)
		out[target] = slices.Compact(names)
	}
	return out
}

func unnamedRoleAddress(formID string, match func(prefix string, limit int) []string) string {
	hex := strings.TrimPrefix(formID, "@")
	if len(hex) <= rpc.ShortIDLen {
		return "@" + hex
	}
	short := hex[:rpc.ShortIDLen]
	if len(match("@"+short, 2)) > 1 || len(match(short, 1)) > 0 {
		return "@" + hex
	}
	return "@" + short
}

func (b *XwalBackend) SeedRoles(ctx context.Context, pace time.Duration) {
	start := time.Now()
	forms := b.Forms()
	for _, f := range forms {
		if ctx.Err() != nil {
			return
		}
		b.roleFromState(f.ID)
		if pace > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pace):
			}
		}
	}
	b.rolesMu.Lock()
	b.roles.ready = true
	n := len(b.roles.byForm)
	b.rolesMu.Unlock()
	slog.Info("role index seeded", "forms", len(forms), "roles", n, "took", time.Since(start).Round(time.Millisecond))
}
