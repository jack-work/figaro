package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/outfit"
	providerPkg "github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

// newOutfitter builds the daemon's one resolver. Snapshots live in the
// runtime dir: they pin a file's bytes for an epoch so a fold never
// straddles an edit, and the guarantee is per daemon run.
func newOutfitter(a *Angelus, loaded *config.Loaded) *outfit.Outfitter {
	dir := ""
	if loaded != nil {
		dir = loaded.ConfigDir
	}
	snap := ""
	if a != nil && a.RuntimeDir != "" {
		snap = filepath.Join(a.RuntimeDir, "outfit-snapshots")
	}
	o := outfit.NewAt(dir, snap)
	o.SetRoots(loaded.OutfitRoots())
	o.SetAssetLayers(loaded.Layers())
	return o
}

func outfitVerLabel(stamped, current, legacy string) string {
	if stamped == "" {
		return ""
	}
	if stamped == current || (legacy != "" && stamped == legacy) {
		return "live"
	}
	if len(stamped) > 8 {
		return stamped[:8]
	}
	return stamped
}

// birthParent is the shared default form when the caller named no outfit,
// else an outfit node for the named closure.
func (h *handlers) birthParent(backend store.Backend, closure form.Patch, outfitName string, named bool) (string, error) {
	if !named {
		return h.ensureDefaultForm(backend, closure, outfitName)
	}
	id, err := backend.CreateOutfit(outfitName, birthPatch(closure, outfitName, ""))
	if err != nil {
		return "", fmt.Errorf("outfit node %q: %w", outfitName, err)
	}
	return id, nil
}

// ensureDefaultForm reuses a clean record without comparison: reusing the
// same node is what shares the rendered prompt prefix. A dirty record is
// re-hashed and reminted only when the files changed.
func (h *handlers) ensureDefaultForm(backend store.Backend, stumpPatch form.Patch, outfitName string) (string, error) {
	rec, err := backend.LoadDefaultForm()
	if err != nil {
		return "", fmt.Errorf("default form record: %w", err)
	}
	if rec != nil {
		_, here := backend.NodeLink(rec.FormID)
		if b, ok := backend.(deleteAsker); !here || ok && b.BeingDeleted(rec.FormID) {
			rec = nil
		}
	}
	if rec != nil && !rec.Dirty {
		return rec.FormID, nil
	}
	birth := birthPatch(stumpPatch, outfitName, "")
	hash, err := store.ContentVersion(birth)
	if err != nil {
		return "", fmt.Errorf("default form hash: %w", err)
	}
	if rec != nil && rec.Dirty && rec.BirthHash == hash {
		if v, verr := backend.FormVersion(rec.FormID); verr == nil && v == rec.BirthVersion {
			rec.Dirty = false
			if err := backend.SaveDefaultForm(rec); err != nil {
				return "", err
			}
			h.flagDefaultFormIfReloadedSince(hash)
			return rec.FormID, nil
		}
	}
	id, version, err := backend.CreateForm("", birth, store.Template())
	if err != nil {
		return "", fmt.Errorf("mint default form: %w", err)
	}
	if err := backend.SaveDefaultForm(&store.DefaultFormRecord{
		FormID: id, BirthHash: hash, BirthVersion: version,
		BundledRoot: outfit.BundledSkillsRoot(),
	}); err != nil {
		return "", err
	}
	slog.Info("default form minted", "form", id, "outfit", outfitName, "hash", hash)
	go collectSupersededDefaultForms(backend)
	h.flagDefaultFormIfReloadedSince(hash)
	return id, nil
}

func (h *handlers) flagDefaultForm() (*store.DefaultFormRecord, error) {
	backend := h.angelus.Backend
	if backend == nil {
		return nil, nil
	}
	rec, err := backend.LoadDefaultForm()
	if err != nil || rec == nil {
		return nil, err
	}
	rec.Dirty = true
	rec.BundledRoot = outfit.BundledSkillsRoot()
	if err := backend.SaveDefaultForm(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

func (h *handlers) flagDefaultFormIfReloadedSince(hash string) {
	loaded, _ := h.settings()
	if patch, err := h.dressDefault(); err == nil {
		now, err := store.ContentVersion(birthPatch(patch, loaded.Config.DefaultOutfit, ""))
		if err == nil && now == hash {
			return
		}
	}
	if _, err := h.flagDefaultForm(); err != nil {
		slog.Error("default form: the outfits were reloaded during a birth and the form is not flagged for it", "err", err)
	}
}

func (h *handlers) outfitReload(ctx context.Context, params json.RawMessage) (interface{}, error) {
	if _, ofit := h.settings(); ofit != nil {
		ofit.Reload()
	}
	rec, err := h.flagDefaultForm()
	if err != nil {
		return nil, err
	}
	if err := h.reloadPolicy(); err != nil {
		return nil, err
	}
	if rec == nil {
		return rpc.OutfitReloadResponse{}, nil
	}
	return rpc.OutfitReloadResponse{Flagged: true, FormID: rec.FormID}, nil
}

// forkDress guarantees a non-empty birth patch; aria_id is re-stamped by
// the boot patch once the child exists.
func forkDress(dress form.Patch, parent string, capByDefault bool, startMax int, policy form.Patch, ownerMade bool, succeeds string) form.Patch {
	dress = form.Merge(policy, dress)
	if capByDefault {
		dress = withFanoutBirthStart(dress, startMax)
	}
	if e, ok := dress.Entry(form.FanoutQuotaKey); !ok || e.IsRemoval() {
		dress = form.Merge(dress, form.Build(form.Snapshot{}, nil, []string{form.FanoutQuotaKey}))
	}
	stamps := map[string]json.RawMessage{form.ForkedFromKey: json.RawMessage(`"` + parent + `"`)}
	if ownerMade {
		stamps[form.OwnerMadeKey] = json.RawMessage(`true`)
	}
	if succeeds != "" {
		stamps[form.SuccessionOfKey] = json.RawMessage(`"` + succeeds + `"`)
	} else {
		dress = form.Merge(dress, form.Build(form.Snapshot{}, nil, []string{form.SuccessionOfKey}))
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, stamps, nil))
}

func birthPolicyNote(parent string, policy form.Patch, err error) string {
	if err != nil {
		return fmt.Sprintf("a fork of %s: %v", parent, err)
	}
	keys := touchedPaths(policy)
	sort.Strings(keys)
	return fmt.Sprintf("a fork of %s would be born under its child policy (%s)", parent, strings.Join(keys, ", "))
}

var fanoutBirthKeys = []string{form.FanoutMaxChildrenKey, form.FanoutQuotaKey}

func withFanoutBirthDefault(dress form.Patch) form.Patch {
	return withFanoutBirthStart(dress, 0)
}

func withFanoutBirthStart(dress form.Patch, startMax int) form.Patch {
	set := map[string]json.RawMessage{}
	for _, key := range fanoutBirthKeys {
		if e, ok := dress.Entry(key); !ok || e.IsRemoval() {
			set[key] = json.RawMessage(`0`)
		}
	}
	if _, ok := set[form.FanoutMaxChildrenKey]; ok && startMax > 0 {
		set[form.FanoutMaxChildrenKey] = json.RawMessage(strconv.Itoa(startMax))
	}
	if len(set) == 0 {
		return dress
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, set, nil))
}

func withQuotaBirthDefault(dress form.Patch) form.Patch {
	if e, ok := dress.Entry(form.FanoutQuotaKey); ok && !e.IsRemoval() {
		return dress
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.FanoutQuotaKey: json.RawMessage(`0`)}, nil))
}

func boundChildFanout(dress form.Patch, inherited form.Snapshot) form.Patch {
	if form.IsLog(inherited.Apply(dress)) {
		return form.Merge(dress, form.Build(form.Snapshot{}, map[string]json.RawMessage{
			form.FanoutMaxChildrenKey: json.RawMessage(`0`),
			form.FanoutQuotaKey:       json.RawMessage(`0`),
		}, nil))
	}
	return withFanoutBirthDefault(dress)
}

func (h *handlers) mintedChildFanout(minter string) (form.Patch, error) {
	snap, err := h.angelus.Backend.FormState(minter)
	if err != nil {
		return form.Patch{}, fmt.Errorf("the board of %s cannot be read for its child policy: %w", minter, err)
	}
	policy, err := form.ChildPolicyPatch(snap, true)
	if p := h.angelus.Policies; !p.Enforces(authz.ChildPolicy) && (err != nil || !policy.IsIdentity()) {
		p.WouldRefuse(authz.ChildPolicy, birthPolicyNote(minter, policy, err))
		return form.Patch{}, nil
	}
	if err != nil {
		return form.Patch{}, err
	}
	set := map[string]json.RawMessage{}
	for _, key := range fanoutBirthKeys {
		if e, ok := policy.Entry(key); ok && !e.IsRemoval() {
			set[key] = e.New
		}
	}
	return form.Build(form.Snapshot{}, set, nil), nil
}

func removesFanoutBirthKey(p form.Patch) bool {
	for _, key := range fanoutBirthKeys {
		if e, ok := p.Entry(key); ok && e.IsRemoval() {
			return true
		}
	}
	return false
}

func forkCharge(birth form.Patch) int {
	if e, ok := birth.Entry(form.FanoutQuotaKey); ok && !e.IsRemoval() {
		if n, ok, err := form.FanoutQuota(form.Snapshot{}.Apply(birth)); err == nil && ok {
			return 1 + n
		}
	}
	return 1
}

func mergePatches(a, b form.Patch) form.Patch {
	return form.Merge(a, b)
}

// childBirthPatch is never empty (cwd is always known), which lets ForkWith demand a patch.
func childBirthPatch(dress form.Patch, cwd string) form.Patch {
	add := map[string]json.RawMessage{}
	if b, err := json.Marshal(cwd); err == nil && cwd != "" {
		add["system.cwd"] = b
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, add, nil))
}

// birthPatch hashes the outfit with its name inside, so two outfits with
// identical bodies and different names stay two identities.
func birthPatch(outfitPatch form.Patch, outfitName, cwd string) form.Patch {
	named := map[string]json.RawMessage{}
	if b, err := json.Marshal(outfitName); err == nil && outfitName != "" {
		named["system.outfit_name"] = b
	}
	p := form.Merge(outfitPatch, form.Build(form.Snapshot{}, named, nil))

	// The version covers the named patch, so it is stamped after it.
	add := map[string]json.RawMessage{}
	if ver, err := store.ContentVersion(p); err == nil {
		if b, mErr := json.Marshal(ver); mErr == nil {
			add["system.outfit_version"] = b
		}
	}
	// aria_id cannot ride the birth patch: the id does not exist yet.
	if b, err := json.Marshal(cwd); err == nil && cwd != "" {
		add["system.cwd"] = b
	}
	return form.Merge(p, form.Build(form.Snapshot{}, add, nil))
}

func birthCwd(requested string) string {
	if isDir(requested) {
		return requested
	}
	if requested != "" {
		slog.Error("birth cwd unusable, falling back to the daemon's", "cwd", requested)
	}
	return daemonDir()
}

func isDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func runtimeFillins(ariaID, cwd string) form.Patch {
	fill := map[string]json.RawMessage{}
	if b, err := json.Marshal(ariaID); err == nil && ariaID != "" {
		fill["aria_id"] = b
	}
	if b, err := json.Marshal(cwd); err == nil && cwd != "" {
		fill["system.cwd"] = b
	}
	return form.Merge(form.Build(form.Snapshot{}, fill, nil), form.EnvironmentPatch())
}

// convBootPatch carries only the runtime fill-ins; the caller's patch is
// already in the birth patch and rendered once in the shared prefix.
func convBootPatch(ariaID, cwd string) form.Patch {
	return runtimeFillins(ariaID, cwd)
}

func bootStamp(cwd string) store.BirthOption {
	return store.Stamped(func(id string) form.Patch { return convBootPatch(id, cwd) })
}

func ariaIDStamp() store.BirthOption {
	return store.Stamped(func(id string) form.Patch { return withAriaID(form.Patch{}, id) })
}

func withAriaID(p form.Patch, ariaID string) form.Patch {
	b, err := json.Marshal(ariaID)
	if err != nil {
		return p
	}
	return form.Merge(p, form.Build(form.Snapshot{}, map[string]json.RawMessage{"aria_id": b}, nil))
}

func patchString(p form.Patch, key string) string {
	e, ok := p.Entry(key)
	if !ok || e.IsRemoval() {
		return ""
	}
	raw := e.New
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func patchInt(p form.Patch, key string) int {
	e, ok := p.Entry(key)
	if !ok || e.IsRemoval() {
		return 0
	}
	raw := e.New
	var n int
	_ = json.Unmarshal(raw, &n)
	return n
}

func knobsFromPatch(p form.Patch) providerPkg.Knobs {
	return providerPkg.Knobs{
		Model:            patchString(p, "system.model"),
		MaxTokens:        patchInt(p, "system.max_tokens"),
		ReminderRenderer: patchString(p, "system.reminder_renderer"),
	}
}
