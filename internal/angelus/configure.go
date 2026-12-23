package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/outfit"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/provider/routed"
)

// outfits is answered by the daemon: the CLI has no notion of where config lives.
func (h *handlers) outfits(_ context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.OutfitsRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
	}
	loaded, ofit := h.settings()

	resp := rpc.OutfitsResponse{Default: loaded.Config.DefaultOutfit}
	idx, err := loaded.OutfitIndex()
	if err != nil {
		return nil, fmt.Errorf("outfits: %w", err)
	}
	resp.Names = idx.Names()
	resp.Refused = outfitRefusalsWire(idx)
	resp.Outfits = outfitListingsWire(idx, loaded.OutfitRoots().Layered())
	for _, lo := range ofit.LockedLayerOverlays(idx.Locked()) {
		resp.LockedLayerOverlays = append(resp.LockedLayerOverlays, rpc.OutfitLockedOverlay{Locked: lo.Locked, Layer: lo.Layer, Path: lo.Path})
	}
	spec := req.Spec
	if strings.TrimSpace(spec) == "" {
		spec = resp.Default
	}
	if strings.TrimSpace(spec) == "" {
		return resp, nil
	}
	names, err := outfit.TermNames(spec)
	if err != nil {
		return nil, err
	}
	resp.Closure = figaro.OutfitClosureWire(ofit.ResolveAll(names))
	if req.Fold {
		patch, err := h.dress(names, nil)
		if err != nil {
			return nil, err
		}
		folded := form.Snapshot{}.Apply(patch)
		resp.Form = &folded
	}
	return resp, nil
}

func (h *handlers) configure(_ context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ConfigureRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	loaded, _ := h.settings()

	var resp rpc.ConfigureResponse
	resp.Refreshed = req.Refresh
	if loaded.ReadOnly && (req.Outfit != "" || req.Body != "" || req.DefaultOutfit != "") {
		return nil, fmt.Errorf("configure: this daemon runs on its config base alone (%s), with no overlay to write; change it in the Nix source", strings.Join(loaded.Bases, ", "))
	}
	if req.DefaultOutfit != "" {
		if err := loaded.RefuseBaseOwned("default_outfit"); err != nil {
			return nil, err
		}
		if err := loaded.RefuseLocked("key:default_outfit"); err != nil {
			return nil, err
		}
	}
	if req.Outfit != "" {
		if err := loaded.RefuseLocked("outfit:" + req.Outfit); err != nil {
			return nil, err
		}
	}
	if req.Outfit != "" || req.Body != "" {
		if req.Outfit == "" || req.Body == "" {
			return nil, fmt.Errorf("configure: outfit and body must be set together")
		}
		if err := outfit.ValidName(req.Outfit); err != nil {
			return nil, err
		}
		path, err := loaded.OutfitWritePath(req.Outfit)
		if err != nil {
			return nil, fmt.Errorf("configure: write outfit: %w", err)
		}
		if path, err = loaded.WriteTarget(path); err != nil {
			return nil, fmt.Errorf("configure: write outfit: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("configure: %w", err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return nil, fmt.Errorf("configure: write outfit: %w", err)
		}
		_, werr := f.WriteString(req.Body)
		cerr := f.Close()
		if werr != nil {
			return nil, fmt.Errorf("configure: write outfit: %w", werr)
		}
		if cerr != nil {
			return nil, fmt.Errorf("configure: write outfit: %w", cerr)
		}
		resp.OutfitPath = path
	}
	if req.DefaultOutfit != "" {
		if err := loaded.SetDefaultOutfit(req.DefaultOutfit); err != nil {
			return nil, fmt.Errorf("configure: %w", err)
		}
		resp.DefaultOutfit = req.DefaultOutfit
	}
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	if req.Refresh || (req.Outfit == "" && req.DefaultOutfit == "") {
		return h.refresh(resp)
	}
	return h.applyOutfitChange(req.DefaultOutfit, resp)
}

func (h *handlers) applyOutfitChange(defaultOutfit string, resp rpc.ConfigureResponse) (interface{}, error) {
	running, _ := h.settings()
	next := running.WithDefaultOutfit(defaultOutfit)
	h.configMu.Lock()
	h.config = next
	if h.outfitter != nil {
		h.outfitter.Reload()
	} else {
		h.outfitter = newOutfitter(h.angelus, next)
	}
	ofit := h.outfitter
	h.configMu.Unlock()
	if _, err := h.flagDefaultForm(); err != nil {
		return nil, fmt.Errorf("configure: the change is written, but the default form is not flagged for it: %w", err)
	}
	ofit.Warm(next.Config.DefaultOutfit)
	idx, err := next.OutfitIndex()
	if err != nil {
		return nil, fmt.Errorf("configure: the outfit is written, but the outfits do not index: %w", err)
	}
	resp.Refused = outfitRefusalsWire(idx)
	return resp, nil
}

func (h *handlers) refresh(resp rpc.ConfigureResponse) (interface{}, error) {
	refuse := func(err error) (interface{}, error) {
		slog.Error("config reload refused; the running config stays", "err", err)
		return nil, fmt.Errorf("configure: %w", err)
	}
	running, _ := h.settings()
	fresh, err := running.Reload()
	if err != nil {
		return refuse(err)
	}
	if err := keepsItsKind(running, fresh); err != nil {
		return refuse(err)
	}
	if keys := config.StartOnlyChanges(running, fresh); len(keys) > 0 {
		return refuse(&config.StartOnlyError{Keys: keys})
	}
	if err := h.angelus.CheckBoxEndpoints(fresh); err != nil {
		return refuse(err)
	}
	var delegations *authz.PreparedDelegations
	if h.angelus.Delegations != nil {
		if delegations, err = authz.PrepareDelegations(fresh.Config.Authz.Delegation); err != nil {
			return refuse(err)
		}
	}
	policies := h.angelus.Policies
	var policy *authz.PreparedPolicy
	if policies != nil {
		if policy, err = policies.Prepare(fresh.PolicyPath(), fresh.BoxesWithEndpoints()); err != nil {
			return refuse(err)
		}
	}
	var troupe *authz.PreparedTroupe
	var troupeBody []byte
	if _, ledger := h.angelus.Peers.(*peer.Ledger); !ledger && policies != nil {
		path, perr := fresh.StaticTroupePolicy()
		if perr != nil {
			return refuse(perr)
		}
		if path != "" {
			troupeBody, err = os.ReadFile(path)
			if err != nil {
				return refuse(err)
			}
			troupe, err = policies.PrepareTroupe(fresh.Config.Troupe.Name, troupeBody)
			if err != nil {
				return refuse(err)
			}
		}
	}
	idx, err := fresh.OutfitIndex()
	if err != nil {
		return refuse(fmt.Errorf("its outfits do not index: %w", err))
	}

	if err := h.angelus.ReloadBoxEndpoints(fresh); err != nil {
		return refuse(err)
	}
	if delegations != nil {
		h.angelus.Delegations.Commit(delegations)
	}
	routed.RegisterDeclared(fresh)
	h.configMu.Lock()
	h.config = fresh
	if h.outfitter != nil {
		h.outfitter.SetRoots(fresh.OutfitRoots())
		h.outfitter.SetAssetLayers(fresh.Layers())
		h.outfitter.Reload()
	} else {
		h.outfitter = newOutfitter(h.angelus, fresh)
	}
	ofit := h.outfitter
	h.pools = pinPoolOutfits(fresh, ofit)
	h.mintPoolNodes(fresh)
	h.configMu.Unlock()
	if policies != nil {
		policies.SetBoxesRequiringClaim(fresh.BoxesRequiringClaim())
		policies.SetEnforcement(authz.EnforcementOf(fresh.Config.Authz))
		policies.Commit(policy)
		slog.Info("authz: policy reloaded", "path", fresh.PolicyPath())
	}
	ofit.Warm(fresh.Config.DefaultOutfit)
	if troupe != nil {
		policies.CommitTroupe(troupe)
		if h.angelus.Issuers != nil && fresh.Config.Authz.TakesTroupeIssuers() {
			doc, _ := authz.ParseTroupeDocument(troupeBody)
			if err := h.angelus.Issuers.SetTroupe(doc.Issuers); err != nil {
				slog.Error("troupe policy: issuers not taken up", "err", err)
			}
		}
	}
	if _, err := h.flagDefaultForm(); err != nil {
		return nil, fmt.Errorf("configure: the config is reloaded, but the default form is not flagged for it: %w", err)
	}
	resp.Refused = outfitRefusalsWire(idx)
	return resp, nil
}

func keepsItsKind(running, fresh *config.Loaded) error {
	switch {
	case running.PoolDaemon() && !fresh.PoolDaemon():
		return errors.New("the new config has no [worker.pools] and this daemon started with one: a pool daemon keeps its refusals until it stops; turn a pool off with enabled = false, or stop the daemon")
	case !running.PoolDaemon() && fresh.PoolDaemon():
		return errors.New("the new config has [worker.pools] and this daemon started without one: a daemon becomes a pool daemon only at start")
	}
	return nil
}

func loadedOutfitPath(h *handlers, name string) string {
	loaded, _ := h.settings()
	if loaded == nil {
		return name
	}
	return loaded.OutfitPath(name)
}

func outfitRefusalsWire(idx config.OutfitIndex) []rpc.OutfitRefusal {
	var out []rpc.OutfitRefusal
	for _, r := range idx.Refusals() {
		out = append(out, rpc.OutfitRefusal{Name: r.Name, Path: r.Path, LockedBy: r.LockedBy})
	}
	return out
}

func outfitListingsWire(idx config.OutfitIndex, layered bool) []rpc.OutfitListing {
	var out []rpc.OutfitListing
	for _, name := range idx.Names() {
		e := idx[name]
		l := rpc.OutfitListing{Name: name, Path: e.Paths[0]}
		if layered {
			l.Origin = outfit.OutfitOrigin(e.Root.Managed)
			l.Shadowed = figaro.OutfitSourcesWire(e.Shadowed)
		}
		out = append(out, l)
	}
	return out
}
