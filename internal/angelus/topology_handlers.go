package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/internal/mark"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/gc"
	"github.com/jack-work/figaro/internal/hierarchy"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/uiir"
)

func (h *handlers) createTopLevel(ctx context.Context, params json.RawMessage) (interface{}, error) {
	if err := h.refuseUnlicensedMint(ctx); err != nil {
		return nil, err
	}
	minter := authz.FigaroOf(ctx)
	if _, boxed := callerBox(ctx); minter == "" || boxed {
		return h.create(ctx, params)
	}
	release, forNode, err := h.angelus.holdBirth(minter, 1, false)
	if err != nil {
		return nil, fmt.Errorf("mint: %s pays for what it mints: %w", minter, err)
	}
	defer release()
	out, err := h.createWith(ctx, params, withQuotaBirthDefault)
	if err != nil {
		return nil, err
	}
	id := out.(rpc.CreateResponse).FigaroID
	forNode(id)
	if err := h.place(h.ownerContext(), id, minter); err != nil {
		slog.Warn("mint: the new figaro stays where it was born, and its minter is not charged", "figaro", id, "minter", minter, "err", err)
	}
	return out, nil
}

func (h *handlers) refuseUnlicensedMint(ctx context.Context) error {
	f := authz.FigaroOf(ctx)
	if f == "" {
		if claimsUnheld(ctx) {
			return errors.New("mint: the caller names a figaro this daemon does not hold")
		}
		return nil
	}
	if _, boxed := callerBox(ctx); boxed {
		return nil
	}
	granted := false
	if p := h.angelus.Policies; p != nil {
		if sub, err := authz.SubjectOf(ctx); err == nil {
			granted = p.WrittenGrant(sub, f, rpc.VerbMint, authz.Daemon)
		}
	}
	refusal := fmt.Errorf("mint: %s may not create a top-level figaro; fork yourself instead (figaro fork %s:1 ...), or have mint:* written in its %s", f, f, form.ScopesKey)
	if h.angelus.Policies.Enforces(authz.KeyGrants) {
		if granted {
			return nil
		}
		return refusal
	}
	ok, err := h.angelus.mayMint(f)
	if err != nil {
		return fmt.Errorf("mint: reading %s's %s: %w", f, form.FanoutMintKey, err)
	}
	if !ok {
		return fmt.Errorf("mint: %s may not create a top-level figaro; fork yourself instead (figaro fork %s:1 ...)", f, f)
	}
	if !granted {
		return h.angelus.Policies.Shadow(authz.KeyGrants, refusal)
	}
	return nil
}

func withoutInherited(key string, inherited form.Snapshot, patch *form.Patch) (form.Snapshot, *form.Patch) {
	if _, has := inherited.Get(key); !has {
		return inherited, patch
	}
	if patch != nil {
		if e, ok := patch.Entry(key); ok && !e.IsRemoval() {
			return inherited.DeletePath(key), patch
		}
	}
	drop := form.Build(form.Snapshot{}, nil, []string{key})
	if patch != nil {
		drop = form.Merge(*patch, drop)
	}
	return inherited.DeletePath(key), &drop
}

func (h *handlers) create(ctx context.Context, params json.RawMessage) (interface{}, error) {
	return h.createWith(ctx, params, nil)
}

func (h *handlers) createWith(ctx context.Context, params json.RawMessage, birth func(form.Patch) form.Patch) (interface{}, error) {
	_, span := figOtel.Start(ctx, "angelus.create")
	defer span.End()

	var req rpc.CreateRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	req.Cwd = hostCwdOf(ctx, req.Cwd)
	if err := h.refuseBoxOutfits(ctx, req.Outfits, true); err != nil {
		return nil, err
	}
	if err := h.refuseUndeclaredOutfits(ctx, req.Outfits); err != nil {
		return nil, err
	}
	if err := h.refuseOutfitGrants(ctx, req.Outfits); err != nil {
		return nil, err
	}

	loaded, _ := h.settings()

	outfitName := loaded.Config.DefaultOutfit
	named := len(req.Outfits) > 0
	if named {
		outfitName = strings.Join(req.Outfits, ",")
	}

	var stumpPatch form.Patch
	var err error
	if named {
		stumpPatch, err = h.dress(req.Outfits, nil)
	} else {
		stumpPatch, err = h.dressDefault()
	}
	if err != nil {
		return nil, err
	}
	if err := h.refuseCallerKeys(ctx, rootBirth(), form.Snapshot{}.Apply(stumpPatch), req.Patch); err != nil {
		return nil, err
	}

	// The child carries only the caller's keys and the runtime fill-ins; the
	// outfit names are in the parent.
	dress, err := h.dress(nil, req.Patch)
	if err != nil {
		return nil, err
	}
	if birth != nil {
		dress = birth(dress)
	}
	base := mergePatches(stumpPatch, dress)
	if err := form.CheckKind(form.Snapshot{}, form.Snapshot{}.Apply(base), true); err != nil {
		return nil, err
	}
	// A named default missing on disk falls through to the missing-provider error.
	if base.IsIdentity() && outfitName == "" {
		return nil, h.errNoDefaultOutfit()
	}

	if patchString(base, "system.provider") == "" {
		return nil, h.errNoProvider(outfitName)
	}
	span.SetAttributes(attribute.String("figaro.outfit", outfitName))

	cwd := birthCwd(req.Cwd)
	owner, err := h.createdFor(ctx)
	if err != nil {
		return nil, err
	}

	backend := h.angelus.Backend

	cbState, _ := form.Open("")
	var id string

	{
		// Forking the shared default form is what shares one rendered prefix
		// and one warm provider cache across every aria on the same outfit.
		formID, serr := h.birthParent(backend, stumpPatch, outfitName, named)
		if serr != nil {
			return nil, serr
		}
		var cerr error
		id, _, cerr = backend.ForkWith(formID, 0, childBirthPatch(dress, cwd), owner, store.AtRoot(), bootStamp(cwd))
		if cerr != nil {
			return nil, fmt.Errorf("mint aria: %w", cerr)
		}
	}
	born := false
	defer func() {
		if !born {
			h.discardBirth(id)
		}
	}()
	{
		children, err := h.childrenBoxOf(ctx)
		if err != nil {
			return nil, err
		}
		if err := h.grantSandboxOn(ctx, id, children); err != nil {
			return nil, err
		}
		if err := h.dropHostCwdInBox(id, patchTouches(dress, "system.cwd")); err != nil {
			return nil, err
		}
		snap, serr := backend.FormState(id)
		if serr != nil {
			return nil, fmt.Errorf("read conversation form: %w", serr)
		}
		cbState.Apply(snap.AsPatch())
	}

	provName, knobs := figaro.ProviderOf(cbState.Snapshot())
	if provName == "" {
		return nil, h.errNoProvider(outfitName)
	}
	span.SetAttributes(
		attribute.String("figaro.provider", provName),
		attribute.String("figaro.model", knobs.Model),
	)
	prov, err := h.boxedFactory()(provName, knobs)
	if err != nil {
		return nil, fmt.Errorf("create provider %q: %w", provName, err)
	}
	toolboxIn := h.toolboxFor(id, cbState)
	box, err := toolboxIn(ctx, knobs.Sandbox)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	born = true
	agent := figaro.NewAgent(figaro.Config{
		ID:              id,
		Provider:        prov,
		ProviderFactory: h.boxedFactory(),
		Models:          h.angelus.Models,
		Toolbox:         box,
		ToolboxIn:       h.rebindToolbox(id, cbState),
		ReapIn:          h.reapIn(id),
		Projector:       uiir.New(box.Tools).Naming(h.angelus.senderName),
		Backend:         backend,
		Form:            cbState,
		Settings:        loaded,
		UICache:         h.angelus.UICache,
		SeedTurns:       h.reader().SeedAgent,
		Decider:         h.methodAsker(),
		DefaultForm:     h.defaultForm,
		Spool:           h.angelus.Spool,
		TellFailure:     h.tellFailure,
		TurnEnded:       h.turnEnded,
	})

	if err := h.angelus.Registry.Register(agent); err != nil {
		agent.Kill()
		return nil, err
	}

	agent.OnTeardown(h.bindAgentToHub(id, agent))
	agent.Redeliver()

	slog.Info("created figaro",
		"id", id, "outfit", outfitName, "provider", provName, "model", knobs.Model)

	return rpc.CreateResponse{FigaroID: id}, nil
}

func (h *handlers) checkForkLT(ariaID string, lt uint64) error {
	if lt == 0 {
		return nil
	}
	log, err := h.angelus.Backend.OpenFigIR(ariaID)
	if err != nil {
		return fmt.Errorf("fork: open %s: %w", ariaID, err)
	}
	entries := log.Read()
	var tail uint64
	if n := len(entries); n > 0 {
		tail = entries[n-1].LT
	}
	if lt > tail {
		return fmt.Errorf("aria %s has no LT %d (its logical time runs 1..%d)", ariaID, lt, tail)
	}
	return nil
}

// forkPointOf maps a turn to the main-LT a fork takes.
func (h *handlers) forkPointOf(ariaID string, turn uint64) (lt uint64, head bool, err error) {
	if turn == 0 {
		return 0, true, nil
	}
	log, err := h.angelus.Backend.OpenFigIR(ariaID)
	if err != nil {
		return 0, false, fmt.Errorf("fork: open %s: %w", ariaID, err)
	}
	first, last, ok := store.TurnStart(log, turn)
	if ok {
		return first - 1, false, nil
	}
	if turn == last+1 {
		return 0, true, nil
	}
	if last > 0 {
		return 0, false, fmt.Errorf("aria %s has no turn %d (it has turns 1..%d; %d is its head)", ariaID, turn, last, last+1)
	}
	return 0, false, fmt.Errorf("aria %s has no turns yet", ariaID)
}

// fork never kills or restarts the addressed trunk: it keeps its id and
// stays live; the alternative is a new dormant conversation.
func (h *handlers) fork(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ForkRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if err := refuseFreshFork(req); err != nil {
		return nil, err
	}
	markPre := mark.Span("fork.part", "part", "pre")
	judged, err := h.angelus.Backend.FormAt(req.FigaroID)
	if err != nil {
		return nil, fmt.Errorf("fork: the board of %s cannot be read to check the patch against it: %w", req.FigaroID, err)
	}
	inherited := judged.Snapshot
	holder := inherited
	claimed := authz.FigaroOf(ctx) != ""
	heir := req.Seat != "" && ((!claimed && h.callerOwns(ctx)) || authz.FigaroOf(ctx) == req.FigaroID)
	keys := h.callerKeysOf(ctx)
	byOwner := keys.owns && !keys.boxed
	lane := claimed && !heir
	if lane && req.Patch != nil && removesFanoutBirthKey(*req.Patch) {
		p := withFanoutBirthDefault(*req.Patch)
		req.Patch = &p
	}
	inherited = inherited.DeletePath(form.FanoutQuotaKey)
	if lane {
		inherited, req.Patch = withoutInherited(form.FanoutMintKey, inherited, req.Patch)
	}
	asked, err := h.dress(req.Outfits, req.Patch)
	if err != nil {
		return nil, err
	}
	if err := h.refuseOutfitGrants(ctx, req.Outfits); err != nil {
		return nil, err
	}
	base, err := h.listedOutfitKeys(ctx, forkOf(req.FigaroID), inherited, req.Outfits)
	if err != nil {
		return nil, err
	}
	if err := h.refuseCallerKeys(ctx, forkOf(req.FigaroID), base, &asked); err != nil {
		return nil, err
	}
	var policy form.Patch
	if !heir {
		policy, err = form.ChildPolicyPatch(inherited, claimed)
		if p := h.angelus.Policies; !p.Enforces(authz.ChildPolicy) && (err != nil || !policy.IsIdentity()) {
			p.WouldRefuse(authz.ChildPolicy, birthPolicyNote(req.FigaroID, policy, err))
			policy, err = form.Patch{}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("fork: %w", err)
		}
	}
	if err := h.refuseUnheldSandbox(ctx, inherited, req.Patch); err != nil {
		return nil, fmt.Errorf("fork: %w", err)
	}
	_, boxed := callerBox(ctx)
	ownerMade := !claimed && !boxed && h.callerOwns(ctx)
	abdicating := req.Abdicates && req.RetireTTL > 0
	var succ *handover
	succeeds := ""
	if abdicating {
		succeeds = req.FigaroID
		if succ, err = h.beginHandover(ctx, req); err != nil {
			return nil, err
		}
		defer succ.unlock()
	}
	startMax := 0
	if lane {
		startMax = h.forkStartMaxChildren(ctx)
	}
	if err := h.precheckFork(req.FigaroID, forkCharge(forkDress(asked, req.FigaroID, lane, startMax, policy, ownerMade, succeeds)), abdicating, ownerMade); err != nil {
		return nil, err
	}
	var cont, alt string
	note := ""
	var forkOwner store.OwnerInfo
	// A turn and an LT both name a fork point; neither is inferable from the other.
	if req.AtTurn > 0 && req.AtLT > 0 {
		return nil, fmt.Errorf("fork: give a turn (:%d) or an LT (.%d), not both", req.AtTurn, req.AtLT)
	}
	atMainLT := req.AtLT
	if req.AtTurn > 0 {
		lt, head, terr := h.forkPointOf(req.FigaroID, req.AtTurn)
		if terr != nil {
			return nil, terr
		}
		if head {
			req.AtTurn = 0
		}
		atMainLT = lt
	}
	if err := h.checkForkLT(req.FigaroID, req.AtLT); err != nil {
		return nil, err
	}
	seatProvider := ""
	if req.Seat != "" {
		if err := h.refuseSucceedWithoutGrant(ctx, req.Seat); err != nil {
			return nil, fmt.Errorf("fork: %w", err)
		}
		if req, seatProvider, err = h.dressForSeat(req); err != nil {
			return nil, err
		}
	}
	if err := h.refuseBoxOutfits(ctx, req.Outfits, !h.headForkOfAConversation(req)); err != nil {
		return nil, err
	}
	dress, err := h.dress(req.Outfits, req.Patch)
	if err != nil {
		return nil, err
	}
	pinned, err := h.childrenBoxOf(ctx, req.FigaroID)
	if req.Seat != "" {
		pinned, err = h.heirBoxOf(ctx, req.Outfits, req.FigaroID)
	}
	if err != nil {
		return nil, fmt.Errorf("fork: %w", err)
	}
	if heir {
		seat, err := h.seatLifetimeBoard(req.Seat)
		if err != nil {
			return nil, err
		}
		dress = withSeatLifetime(dress, holder, seat)
	} else if req.Seat == "" && !boxed && h.isConversation(req.FigaroID) {
		dress = h.withForkIdle(dress, policy, inherited)
	}
	if !byOwner && !heir {
		if err := h.refuseLongerLifetimeAtFork(forkOf(req.FigaroID), inherited.Apply(dress)); err != nil {
			return nil, err
		}
	}
	// interior is read off the coordinate, not the LT: forking at turn 1 has
	// LT 0, which is also the head-fork sentinel.
	interior := req.AtTurn > 0 || req.AtLT > 0
	fresh := req.Fresh
	where := fmt.Sprintf("turn %d", req.AtTurn)
	if req.AtLT > 0 {
		where = fmt.Sprintf("LT %d", req.AtLT)
	}
	if interior {
		if owner, err := h.angelus.Backend.OwnerResolution(req.FigaroID, atMainLT); err == nil {
			forkOwner = owner
			switch {
			case owner.IsRoot:
				note = fmt.Sprintf("%s is the genesis root: spawned a fresh outfitless conversation there", where)
			case owner.Outfit != "":
				note = fmt.Sprintf("%s is in outfit %s: spawned a fresh conversation under it", where, owner.Outfit)
			case owner.Trunk != "" && owner.Trunk != req.FigaroID:
				note = fmt.Sprintf("%s lives in trunk %s: branching there, placed under %s", where, owner.Trunk, req.FigaroID)
			}
		}
	}
	runFork := func() error {
		markBirth := mark.Span("fork.birth", "interior", interior)
		parentMeta := h.forkMetaSnapshot(req.FigaroID)
		// The branch and its dressing are one call: a patch sent afterwards
		// can be acked on the parent and miss the child.
		at := uint64(0)
		if interior {
			at = atMainLT
		}
		birth := forkDress(dress, req.FigaroID, lane, startMax, policy, ownerMade, succeeds)
		release := func() {}
		if !ownerMade {
			var err error
			if release, err = h.angelus.holdFork(req.FigaroID, forkCharge(birth), abdicating); err != nil {
				return err
			}
		}
		reapedBefore := h.angelus.isReaped(req.FigaroID)
		markStore := mark.Span("fork.store", "interior", interior)
		if fresh {
			if birth, err = h.freshBirth(req.FigaroID, holder, birth); err == nil {
				alt, err = h.bearFresh(ctx, req.FigaroID, holder, req.Outfits, birth)
			}
		} else {
			opts := []store.BirthOption{mintedBy(ctx), ariaIDStamp()}
			if !byOwner {
				opts = append(opts, store.BoundBy(h.boundByTheLiveBoard(req.FigaroID, birth)))
			}
			alt, _, err = h.angelus.Backend.ForkWith(req.FigaroID, at, birth, opts...)
		}
		markStore()
		release()
		if err != nil {
			return err
		}
		defer markBirth()
		markStep := mark.Span("fork.step", "step", "board-clamp-place")
		if cerr := h.refuseForkOfAMovedBoard(ctx, req.FigaroID, judged.Version); cerr != nil {
			h.discardBirth(alt)
			alt = ""
			return cerr
		}
		if !byOwner && !heir {
			if cerr := h.clampToHolderLifetime(alt, holder); cerr != nil {
				h.discardBirth(alt)
				alt = ""
				return cerr
			}
		}
		if !reapedBefore && h.angelus.isReaped(req.FigaroID) {
			h.discardBirth(alt)
			alt = ""
			return fmt.Errorf("fork: %s was killed while its fork was being born; the fork was discarded", req.FigaroID)
		}
		if seatProvider != "" {
			if serr := h.fixSeatProvider(alt, seatProvider); serr != nil {
				h.discardBirth(alt)
				alt = ""
				return serr
			}
		}
		if interior && forkOwner.Trunk != "" && forkOwner.Trunk != req.FigaroID {
			if merr := h.place(ctx, alt, req.FigaroID); merr != nil {
				slog.Warn("fork: stays under the owner of its cut", "alt", alt, "under", forkOwner.Trunk, "err", merr)
			}
		}
		markStep()
		markStep = mark.Span("fork.step", "step", "sandbox")
		if gerr := h.grantSandboxOn(ctx, alt, pinned); gerr != nil {
			h.discardBirth(alt)
			alt = ""
			return gerr
		}
		if pinned != "" {
			if derr := h.dropHostCwdInBox(alt, patchTouches(dress, "system.cwd")); derr != nil {
				h.discardBirth(alt)
				alt = ""
				return derr
			}
		}
		markStep()
		markStep = mark.Span("fork.step", "step", "studies")
		if serr := h.alignForkStudies(alt, req.FigaroID, req.Studies); serr != nil {
			h.discardBirth(alt)
			alt = ""
			return serr
		}
		markStep()
		markStep = mark.Span("fork.step", "step", "unreadable")
		if serr := h.dropUnreadableStudies(alt); serr != nil {
			h.discardBirth(alt)
			alt = ""
			return serr
		}
		markStep()
		markStep = mark.Span("fork.step", "step", "meta")
		cont = req.FigaroID
		h.seedForkMeta(parentMeta, req.FigaroID, alt, atMainLT, interior, fresh, forkOwner)
		markStep()
		return nil
	}

	markPre()
	if err := runFork(); err != nil {
		return nil, fmt.Errorf("fork %q: %w", req.FigaroID, err)
	}
	var seated *rpc.SeatResponse
	if abdicating {
		if seated, err = h.completeHandover(ctx, req, alt, succ); err != nil {
			return nil, err
		}
	}
	h.reader().ForkedFrom(alt, req.FigaroID)
	slog.Info("forked figaro", "parent", req.FigaroID, "turn", req.AtTurn, "lt", atMainLT, "continuation", cont, "alternative", alt)
	return rpc.ForkResponse{Parent: req.FigaroID, Continuation: cont, Alternative: alt, OwnerNote: note, Seated: seated, Retired: seated != nil}, nil
}

func (h *handlers) precheckFork(parent string, charge int, abdicating, ownerMade bool) error {
	maxErr, quotaErr := h.forkRefusals(parent, charge, abdicating, ownerMade)
	if maxErr != nil {
		return maxErr
	}
	if h.angelus.Policies.Enforces(authz.Quota) {
		return quotaErr
	}
	return nil
}

func (h *handlers) forkRefusals(parent string, charge int, abdicating, ownerMade bool) (maxErr, quotaErr error) {
	if ownerMade {
		return nil, nil
	}
	if abdicating {
		return nil, nil
	}
	if err := h.admitMaxChildren(parent); err != nil {
		return err, nil
	}
	return nil, h.angelus.settledFanout().fits(parent, charge)
}

func (h *handlers) forkStartMaxChildren(ctx context.Context) int {
	cfg, _ := h.settings()
	start := cfg.ForkMaxChildren()
	if start == 0 {
		return 0
	}
	forker := authz.FigaroOf(ctx)
	snap, err := h.angelus.Backend.FormState(forker)
	if err != nil {
		return 0
	}
	own, capped, err := form.FanoutMaxChildren(snap)
	if err != nil {
		return 0
	}
	if capped && own < start {
		return own
	}
	return start
}

func (h *handlers) admitMaxChildren(parent string) error {
	max, ok, err := h.angelus.fanoutLimit(parent)
	if err != nil {
		return fmt.Errorf("fork: the limit of %s cannot be read to admit the fork: %w", parent, err)
	}
	if !ok {
		return nil
	}
	if n := h.angelus.liveChildCount(parent); n >= max {
		return maxChildrenRefusal(parent, n, max)
	}
	return nil
}

func (h *handlers) headForkOfAConversation(req rpc.ForkRequest) bool {
	if req.AtTurn > 0 || req.AtLT > 0 || req.Fresh {
		return false
	}
	return h.isConversation(req.FigaroID)
}

func (h *handlers) isConversation(id string) bool {
	n, ok := h.angelus.Backend.NodeLink(id)
	return ok && n.Kind == store.KindConversation
}

func (h *handlers) forkMetaSnapshot(parent string) *store.AriaMeta {
	meta, _ := h.angelus.Backend.Meta(parent)
	if meta == nil {
		meta = &store.AriaMeta{}
	}
	copy := *meta
	var live figaro.Figaro
	if h.angelus.Registry != nil {
		live = h.angelus.Registry.Get(parent)
	}
	if live != nil {
		info := live.Info()
		copy.MessageCount = info.MessageCount
		copy.TokensIn = info.TokensIn
		copy.TokensOut = info.TokensOut
		copy.CacheReadTokens = info.CacheReadTokens
		copy.CacheWriteTokens = info.CacheWriteTokens
		copy.Provider = info.Provider
		copy.Model = info.Model
		copy.Mantra = info.Mantra
		copy.Cwd = info.Cwd
		copy.OutfitName = info.OutfitName
		copy.OutfitVersion = info.OutfitVersion
		copy.ContextTokens = info.ContextTokens
		copy.ContextExact = info.ContextExact
		copy.CreatedAtMS = info.CreatedAt.UnixMilli()
		copy.LastFigaroLT = info.LastFigaroLT
	}
	return &copy
}

func (h *handlers) seedForkMeta(meta *store.AriaMeta, parent, child string, atMainLT uint64, interior, fresh bool, owner store.OwnerInfo) {
	if meta == nil {
		return
	}
	copy := *meta
	copy.CreatedAtMS = time.Now().UnixMilli()
	copy.LastAccessMS = 0
	own, _ := h.angelus.Backend.Meta(child)
	if own == nil {
		own = &store.AriaMeta{}
	}
	if own.CreatedAtMS != 0 {
		copy.CreatedAtMS = own.CreatedAtMS
	}
	copy.SetLifetime(own.Lifetime())
	copy.LastAccessMS = 0
	copy.Refold = copy.Refold || copy.Kind != meta.Kind
	if fresh {
		copy.MessageCount, copy.TurnCount = 0, 0
		copy.TokensIn, copy.TokensOut, copy.CacheReadTokens, copy.CacheWriteTokens = 0, 0, 0, 0
		copy.ContextTokens, copy.ContextExact = 0, false
		copy.LastFigaroLT = 0
		copy.Provider, copy.Model, copy.Mantra, copy.Cwd = h.dressedAs(child)
		copy.OutfitName, copy.OutfitVersion = "", ""
		if outfit, ok := h.angelus.Backend.Node(h.outfitAncestor(child)); ok && outfit.Kind == string(outfitKind) {
			copy.OutfitName, copy.OutfitVersion = outfit.Outfit, outfit.Version
		}
	}
	if interior {
		held := h.heldBy(parent, child, atMainLT)
		copy.MessageCount = held.MessageCount
		copy.TurnCount = held.TurnCount
		copy.TokensIn = 0
		copy.TokensOut = 0
		copy.CacheReadTokens = 0
		copy.CacheWriteTokens = 0
		copy.ContextTokens, copy.ContextExact = held.ContextTokens, held.ContextExact
		copy.LastFigaroLT = atMainLT
		copy.Provider, copy.Model, copy.Mantra, copy.Cwd = h.dressedAs(child)
		copy.OutfitName = ""
		copy.OutfitVersion = ""
		if !owner.IsRoot {
			outfitID := owner.Outfit
			if outfitID == "" {
				outfitID = h.outfitAncestor(parent)
			}
			if outfit, ok := h.angelus.Backend.Node(outfitID); ok && outfit.Kind == string(outfitKind) {
				copy.OutfitName = outfit.Outfit
				copy.OutfitVersion = outfit.Version
			}
		}
	}

	if err := h.angelus.Backend.SetMeta(child, &copy); err != nil {
		slog.Warn("seed fork metadata", "aria", child, "err", err)
	}
}

func (h *handlers) outfitAncestor(id string) string {
	for id != "" {
		node, ok := h.angelus.Backend.NodeLink(id)
		if !ok {
			return ""
		}
		if node.Kind == string(outfitKind) {
			return node.ID
		}
		id = node.Parent
	}
	return ""
}

func (h *handlers) dressedAs(id string) (provider, model, mantra, cwd string) {
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return "", "", "", ""
	}
	get := func(key string) string {
		if v := snap.Lookup(key); v != nil {
			return *v
		}
		return ""
	}
	return get("system.provider"), get("system.model"), get("mantra"), get("system.cwd")
}

// heldBy moves the parent's sidecar to the fork point rather than fold the
// child's history from LT 1, then folds the child's own birth records.
func (h *handlers) heldBy(parent, child string, atMainLT uint64) store.AriaMeta {
	var held store.AriaMeta
	log, err := h.angelus.Backend.OpenFigIR(child)
	if err != nil {
		return held
	}
	base, _ := h.angelus.Backend.Meta(parent)
	from, ferr := h.angelus.Backend.OpenFigIR(parent)
	if base != nil && ferr == nil {
		if at, ok := store.HeldThrough(from, *base, atMainLT); ok {
			if tail, ok := log.PeekTail(); ok && tail.LT > atMainLT {
				for _, e := range log.ReadFrom(atMainLT+1, int(tail.LT-atMainLT)) {
					if e.LT > atMainLT {
						at.Fold(e)
					}
				}
			}
			return at
		}
	}
	for _, e := range log.Read() {
		held.Fold(e)
	}
	return held
}

func (h *handlers) gc(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.GCRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
	}
	caller := gc.Caller{Principal: authz.PrincipalText(authz.PrincipalOf(ctx))}
	c := h.collector()
	p, err := c.Plan(gc.Selector{}, caller)
	if err != nil {
		return nil, err
	}
	if p, err = c.Take(p.Run, caller.Principal); err != nil {
		return nil, err
	}
	failed := map[string]string{}
	if !req.DryRun {
		res, err := c.Apply(p)
		if err != nil {
			return nil, err
		}
		for _, f := range append(res.Failed, res.Dropped...) {
			failed[f.ID] = f.Why
		}
		if len(res.Collected) > 0 {
			slog.Info("collected outfit versions", "count", len(res.Collected))
		}
	}
	resp := rpc.GCResponse{DryRun: req.DryRun}
	for _, s := range p.Stumps {
		entry := rpc.GCStump{ID: s.ID, Outfit: s.Outfit, Version: s.Version, Children: s.Children}
		if s.Children == 0 {
			entry.Collected = true
			if why, bad := failed[s.ID]; bad {
				entry.Collected, entry.Err = false, why
			}
		}
		if entry.Collected {
			resp.Collected++
		}
		resp.Stumps = append(resp.Stumps, entry)
	}
	pass := h.angelus.retainForms(ctx, req.DryRun)
	resp.Retention, resp.FormsPlanned = string(pass.Mode), pass.DryRun
	if pass.Err != nil {
		resp.FormsErr = pass.Err.Error()
	}
	for _, f := range pass.Forms {
		resp.Forms = append(resp.Forms, rpc.GCForm{ID: f.ID, Pins: f.Pins, Segments: f.Dropped, Bytes: f.Bytes})
	}
	return resp, nil
}

func (h *handlers) normalize(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.NormalizeRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
	}
	report, err := h.angelus.Backend.Normalize(req.DryRun)
	if errors.Is(err, store.ErrNoTrunkCapability) {
		return rpc.NormalizeResponse{Unsupported: true}, nil
	}
	if err != nil {
		return nil, err
	}
	resp := rpc.NormalizeResponse{DryRun: req.DryRun, Detached: []rpc.NormalizedAria{}, Dropped: []rpc.DroppedOverride{}}
	named := func(id string) rpc.NormalizedAria {
		_, words := names(h.angelus.Backend, id)
		return rpc.NormalizedAria{ID: id, Handle: words}
	}
	for _, id := range report.Detached {
		resp.Detached = append(resp.Detached, named(id))
	}
	for _, st := range report.Dropped {
		_, under := names(h.angelus.Backend, st.Under)
		resp.Dropped = append(resp.Dropped, rpc.DroppedOverride{NormalizedAria: named(st.ID), Under: st.Under, UnderHandle: under, Reason: st.Reason})
	}
	if !req.DryRun {
		slog.Info("normalized", "detached", len(resp.Detached), "dropped", len(resp.Dropped))
	}
	return resp, nil
}

func importedKeys(p form.Patch) map[string]json.RawMessage {
	keys := map[string]json.RawMessage{}
	for _, e := range p.Entries() {
		if e.IsRemoval() || studyKeyPath(e.Key) || form.WriterOf(e.Key) == form.WriterRuntime {
			continue
		}
		keys[e.Key] = e.New
	}
	return keys
}

func studyKeyPath(k string) bool {
	for _, root := range append(form.RuntimeDrops(figaro.StudiesKey), form.StudyKeysKey) {
		if k == root || strings.HasPrefix(k, root+".") {
			return true
		}
	}
	return false
}

func importedStudies(p form.Patch) map[string][]string {
	snap := form.Snapshot{}.Apply(p)
	if keyed, _ := form.StudiesKeyed(snap); !keyed.IsIdentity() {
		snap = snap.Apply(keyed)
	}
	out := map[string][]string{}
	for _, f := range form.Studies(snap) {
		out[f] = form.StudyKeys(snap, f)
	}
	return out
}

func (h *handlers) importAria(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ImportRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if box, ok := callerBox(ctx); ok {
		return nil, fmt.Errorf("import: box %s may not import an aria: an export carries any form key", box)
	}
	if req.Outfit == "" {
		return nil, errors.New("import: no outfit named")
	}
	if !h.callerKeysOf(ctx).owns {
		if err := h.refuseCallerKeys(ctx, lineage{}, form.Snapshot{}, &req.OutfitPatch); err != nil {
			return nil, fmt.Errorf("import: outfit %q: %w", req.Outfit, err)
		}
		imported := form.Build(form.Snapshot{}, importedKeys(req.Form), nil)
		if err := h.refuseCallerKeys(ctx, rootBirth(), form.Snapshot{}, &imported); err != nil {
			return nil, fmt.Errorf("import: %w", err)
		}
		for formID, keys := range importedStudies(req.Form) {
			if h.angelus.Policies == nil || h.allowed(ctx, rpc.VerbRead, authz.Aria(formID)) == nil {
				continue
			}
			if err := h.shadowKeyGrants(ctx, h.studiesOnlyReadableKeys(ctx, "", rpc.StudyRequest{FormID: formID, Keys: keys})); err != nil {
				return nil, fmt.Errorf("import: %w", err)
			}
		}
	}
	outfitID, err := h.angelus.Backend.CreateOutfit(req.Outfit, req.OutfitPatch)
	if err != nil {
		return nil, fmt.Errorf("import: outfit %q: %w", req.Outfit, err)
	}
	var id string
	if kind := form.KindOf(form.Snapshot{}.Apply(req.Form)); kind != "" {
		raw, _ := json.Marshal(kind)
		id, _, err = h.angelus.Backend.ForkWith(outfitID, 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KindKey: raw}, nil), mintedBy(ctx), store.AtRoot())
	} else {
		id, err = h.angelus.Backend.CreateConversation(outfitID, mintedBy(ctx), store.AtRoot())
	}
	if err != nil {
		return nil, fmt.Errorf("import: create conversation: %w", err)
	}
	log, err := h.angelus.Backend.OpenFigIR(id)
	if err != nil {
		return nil, fmt.Errorf("import: open %q: %w", id, err)
	}
	for i, m := range req.Messages {
		if _, err := log.Append(arialog.Entry[message.Message]{Payload: m}); err != nil {
			return nil, fmt.Errorf("import: append message %d of %d: %w", i+1, len(req.Messages), err)
		}
	}
	// The form last, as one patch; aria_id is re-stamped because the export
	// carries the id it had in the source store.
	keys := importedKeys(req.Form)
	studies := importedStudies(req.Form)
	if b, mErr := json.Marshal(id); mErr == nil {
		keys["aria_id"] = b
	}
	if _, err := h.angelus.Backend.ApplyForm(id, form.Build(form.Snapshot{}, keys, nil)); err != nil {
		return nil, fmt.Errorf("import: form: %w", err)
	}
	children, err := h.childrenBoxOf(ctx)
	if err == nil {
		err = h.grantSandboxOn(ctx, id, children)
	}
	if err != nil {
		h.discardBirth(id)
		return nil, fmt.Errorf("import: %w", err)
	}
	for _, formID := range slices.Sorted(maps.Keys(studies)) {
		if _, err := studyThroughStore(h.angelus.Backend, id, formID, studies[formID], false); err != nil {
			slog.Warn("import: could not restore a study",
				"aria", id, "form", formID, "err", err)
		}
	}
	meta := &store.AriaMeta{
		OutfitName: req.Outfit,
		Mantra:     req.Mantra,
		Provider:   req.Provider,
		Model:      req.Model,
	}
	if snap, err := h.angelus.Backend.FormState(id); err == nil {
		meta.Kind = form.KindOf(snap)
	}
	for _, e := range log.Read() {
		meta.Fold(e)
	}
	if err := h.angelus.Backend.SetMeta(id, meta); err != nil {
		slog.Warn("import: set meta", "id", id, "err", err)
	}
	slog.Info("imported aria", "id", id, "outfit", req.Outfit, "messages", len(req.Messages))
	return rpc.ImportResponse{
		FigaroID: id, Outfit: req.Outfit, Messages: len(req.Messages), WasID: req.WasID,
	}, nil
}

func (h *handlers) place(ctx context.Context, id, under string) error {
	by, err := h.angelus.topologyPrincipal(ctx)
	if err != nil {
		return err
	}
	_, err = h.angelus.topology().Apply(ctx, by, hierarchy.Plan{Op: hierarchy.Place, Node: id, To: under})
	return err
}

func (h *handlers) promote(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.PromoteRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	by, err := h.angelus.topologyPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	p, err := h.angelus.topology().Apply(ctx, by, hierarchy.Plan{Op: hierarchy.Promote, Node: req.FigaroID, Levels: req.Levels})
	if prop, ok := h.parkedProposal(ctx, err); ok {
		return rpc.PromoteResponse{FigaroID: req.FigaroID, Parked: prop}, nil
	}
	if errors.Is(err, hierarchy.ErrUnsupported) {
		return rpc.PromoteResponse{FigaroID: req.FigaroID, Unsupported: true}, nil
	}
	if errors.Is(err, hierarchy.ErrAtTop) {
		return rpc.PromoteResponse{FigaroID: req.FigaroID, Climbed: 0, AtStump: true}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("promote %q: %w", req.FigaroID, err)
	}
	slog.Info("promoted figaro", "trunk", req.FigaroID, "levels", req.Levels, "climbed", p.Levels)
	return rpc.PromoteResponse{FigaroID: req.FigaroID, Climbed: p.Levels}, nil
}

func (h *handlers) demote(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.DemoteRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	return h.demoteUnder(ctx, req)
}

func (h *handlers) seat(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.SeatRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	roles, err := h.angelus.rolesOrScan()
	if err != nil {
		return nil, fmt.Errorf("seat: which roles %s holds cannot be read: %w", req.FigaroID, err)
	}
	if err := h.refuseSucceedWithoutGrant(ctx, roles.holding(req.FigaroID)...); err != nil {
		return nil, err
	}
	ttl, err := h.seatLifetime(ctx, req.FigaroID)
	if err != nil {
		return nil, err
	}
	r := h.seatInPlaceOf(ctx, req.Successor, req.FigaroID, false)
	if r.FailedAt != "" || ttl == nil {
		return r, nil
	}
	ss, err := h.angelus.Backend.FormState(req.Successor)
	if have, ok := ss.Get(store.SystemTTLKey); err == nil && ok && bytes.Equal(have, ttl) {
		return r, nil
	}
	if err == nil {
		_, err = h.angelus.Backend.ApplyForm(req.Successor, form.Build(ss, map[string]json.RawMessage{store.SystemTTLKey: ttl}, nil))
	}
	if err != nil {
		r.FailedAt, r.Error = "ttl", fmt.Sprintf("%s holds the seat but kept its own system.ttl: %v", req.Successor, err)
	}
	return r, nil
}

func (h *handlers) seatLifetime(ctx context.Context, pred string) (json.RawMessage, error) {
	caller := authz.FigaroOf(ctx)
	if caller == "" && !h.callerOwns(ctx) {
		return nil, nil
	}
	if caller != "" && caller != pred {
		return nil, fmt.Errorf("seat: only %s itself or the owner seats a successor in its place, not figaro %s", pred, caller)
	}
	snap, err := h.angelus.Backend.FormState(pred)
	if err != nil {
		return nil, fmt.Errorf("seat: read %s: %w", pred, err)
	}
	if store.RetiredIn(snap) {
		return nil, nil
	}
	if ttl, ok := snap.Get(store.SystemTTLKey); ok {
		return ttl, nil
	}
	return json.RawMessage(`"0"`), nil
}

func (h *handlers) seatInPlaceOf(ctx context.Context, successor, pred string, retires bool) rpc.SeatResponse {
	var r rpc.SeatResponse
	by, err := h.angelus.topologyPrincipal(ctx)
	var p hierarchy.Plan
	if err == nil {
		p, err = h.angelus.topology().Apply(ctx, by, hierarchy.Plan{Op: hierarchy.Seat, Node: pred, To: successor, Retires: retires})
	}
	if errors.Is(err, hierarchy.ErrUnsupported) {
		r.Demote = rpc.DemoteResponse{FigaroID: pred, Unsupported: true}
		return r
	}
	if err != nil {
		r.FailedAt, r.Error = "place", fmt.Sprintf("seating %s in %s's place moved nothing: %s", successor, pred, err)
		return r
	}
	r.Placed = len(p.Moves) > 0
	if r.Placed && !h.angelus.bornOf(successor, pred) {
		if qerr := h.angelus.moveQuota(pred, successor); qerr != nil {
			slog.Error("fanout: the seat moved the figaro but not its quota", "pred", pred, "succ", successor, "err", qerr)
		}
	}
	h.seated.Store(successor, pred)
	slog.Info("seated figaro", "predecessor", pred, "successor", successor)
	r.Demote = rpc.DemoteResponse{FigaroID: pred, Under: successor, Preferred: true}
	return r
}

func (h *handlers) demoteUnder(ctx context.Context, req rpc.DemoteRequest) (rpc.DemoteResponse, error) {
	by, err := h.angelus.topologyPrincipal(ctx)
	if err != nil {
		return rpc.DemoteResponse{}, err
	}
	p, err := h.angelus.topology().Apply(ctx, by, hierarchy.Plan{Op: hierarchy.Demote, Node: req.FigaroID, To: req.Prefer})
	if prop, ok := h.parkedProposal(ctx, err); ok {
		return rpc.DemoteResponse{FigaroID: req.FigaroID, Under: p.To, Parked: prop}, nil
	}
	if errors.Is(err, hierarchy.ErrUnsupported) {
		return rpc.DemoteResponse{FigaroID: req.FigaroID, Unsupported: true}, nil
	}
	if err != nil {
		return rpc.DemoteResponse{}, fmt.Errorf("demote %q: %w", req.FigaroID, err)
	}
	under := p.To
	slog.Info("demoted figaro", "trunk", req.FigaroID, "under", under)
	return rpc.DemoteResponse{FigaroID: req.FigaroID, Under: under, Preferred: under != "" && under == req.Prefer}, nil
}

func (h *handlers) placeUnder(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.PlaceRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if req.Under == "" {
		return nil, fmt.Errorf("place %q: name the figaro or form to draw it under", req.FigaroID)
	}
	under := req.Under
	if h.allowed(ctx, rpc.VerbRead, authz.Aria(under)) != nil {
		return nil, fmt.Errorf("aria %s not found", req.Under)
	}
	resp := rpc.PlaceResponse{FigaroID: req.FigaroID, Under: under}
	p, err := h.drawUnder(ctx, req.FigaroID, under)
	if prop, ok := h.parkedProposal(ctx, err); ok {
		resp.Parked = prop
		return resp, nil
	}
	if errors.Is(err, hierarchy.ErrUnsupported) {
		resp.Unsupported = true
		return resp, nil
	}
	if err != nil {
		return nil, fmt.Errorf("place %q under %q: %w", req.FigaroID, under, err)
	}
	resp.Moved = slices.ContainsFunc(p.Moves, func(m hierarchy.Move) bool { return m.Node == req.FigaroID })
	slog.Info("placed figaro", "trunk", req.FigaroID, "under", under, "moved", resp.Moved)
	return resp, nil
}

func (h *handlers) drawUnder(ctx context.Context, id, under string) (hierarchy.Plan, error) {
	by, err := h.angelus.topologyPrincipal(ctx)
	if err != nil {
		return hierarchy.Plan{}, err
	}
	return h.angelus.topology().Apply(ctx, by, hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{id: under}})
}

func (h *handlers) kill(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.KillRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if req.Recursive && req.KeepChildren {
		return nil, fmt.Errorf("kill %s: -r takes its children and --keep-children lifts them; ask for one", req.FigaroID)
	}
	if req.IfVersion != 0 && (!req.Now || req.Recursive || req.KeepChildren) {
		return nil, fmt.Errorf("rm %s --if-version: a conditional rm takes one form, now: a recursive rm would seal the members before the named form's version is judged, and a deferred one would judge it at the purge", req.FigaroID)
	}
	by, err := h.angelus.topologyPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	asked := hierarchy.Plan{Op: hierarchy.Kill, Node: req.FigaroID, Recursive: true}
	if req.KeepChildren {
		asked = hierarchy.Plan{Op: hierarchy.Kill, Node: req.FigaroID, Lift: true}
	}
	checked, err := h.angelus.topology().Check(ctx, by, asked)
	err = deleteSetChanged(err)
	if err != nil {
		switch {
		case req.Recursive:
			return nil, fmt.Errorf("kill -r %s: %w", req.FigaroID, err)
		case req.KeepChildren:
			return nil, fmt.Errorf("kill --keep-children %s: %w", req.FigaroID, err)
		}
		return nil, fmt.Errorf("kill %s: %w", req.FigaroID, err)
	}
	if h.afterKillCheck != nil {
		h.afterKillCheck()
	}
	grace := time.Duration(req.GraceMS) * time.Millisecond
	if box, ok := h.config.BoxPurgeGrace(h.angelus.sandboxOf(req.FigaroID)); ok {
		if grace <= 0 || grace > box {
			grace = box
		}
	} else if grace <= 0 {
		grace = h.config.KillGrace()
	}
	if !req.Now && grace > 0 {
		if until, ok, err := h.reapKilled(ctx, by, req.FigaroID, req.Recursive, req.KeepChildren, time.Now().Add(grace), checked.Delete); ok || err != nil {
			if err != nil {
				return nil, err
			}
			return rpc.KillResponse{OK: true, PurgeAt: until.UnixMilli(), Roles: h.angelus.rolesIn(checked.Delete), Lifted: liftedIn(checked), Reaped: orSelf(checked.Delete, req.FigaroID)}, nil
		}
	}
	expect := checked.Delete
	if !req.Recursive && len(expect) > 1 {
		expect = nil
	}
	if group, reaped := h.angelus.reapedGroupOf(req.FigaroID); reaped && !sameMembers(group.nodes, checked.Delete) {
		return nil, fmt.Errorf("%w: %s was reaped with %v, and a delete of it now takes %v; nothing was purged", store.ErrDeleteSetChanged, req.FigaroID, group.nodes, checked.Delete)
	}
	if req.IfVersion != 0 {
		v, err := h.angelus.Backend.FormVersion(req.FigaroID)
		if err != nil {
			return nil, fmt.Errorf("rm %s --if-version: its version cannot be read, so nothing was removed: %w", req.FigaroID, err)
		}
		if v != req.IfVersion {
			return nil, fmt.Errorf("rm %s: %w: at version %d, not %d: re-read and retry", req.FigaroID, store.ErrFormMoved, v, req.IfVersion)
		}
	}
	roles := h.angelus.rolesIn(checked.Delete)
	removed, err := h.removeAria(ctx, by, hierarchy.Plan{Op: hierarchy.Kill, Node: req.FigaroID, Recursive: req.Recursive, Lift: req.KeepChildren, Delete: expect, FormAt: req.IfVersion})
	if err != nil {
		return nil, err
	}
	return rpc.KillResponse{OK: true, Removed: removed, Roles: roles, Lifted: liftedIn(checked)}, nil
}

func liftedIn(p hierarchy.Plan) []string {
	var out []string
	for _, m := range p.Moves {
		if m.Lift {
			out = append(out, m.Node)
		}
	}
	return out
}

// RemoveAria is the whole of a deletion: agent, background sessions, bytes, endpoint.
func (h *handlers) RemoveAria(id string, recursive bool) error {
	op := hierarchy.Discard
	if recursive {
		op = h.systemDelete(id)
	}
	_, err := h.removeAria(context.Background(), hierarchy.System, hierarchy.Plan{Op: op, Node: id, Recursive: recursive})
	return err
}

func (h *handlers) RemoveAriaIf(id string, expect []string) error {
	_, err := h.removeAria(context.Background(), hierarchy.System, hierarchy.Plan{Op: h.systemDelete(id), Node: id, Recursive: true, Delete: expect})
	return err
}

func (h *handlers) purgeAriaIf(id string, expect []string) error {
	_, err := h.removeAria(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Purge, Node: id, Recursive: true, Delete: expect})
	return err
}

func (h *handlers) systemDelete(id string) hierarchy.Op {
	if h.angelus.isReapedRoot(id) {
		return hierarchy.Purge
	}
	return hierarchy.Sweep
}

func (h *handlers) removeAria(ctx context.Context, by hierarchy.Principal, asked hierarchy.Plan) ([]string, error) {
	id := asked.Node
	var plan hierarchy.Plan
	if h.angelus.Backend != nil {
		var err error
		plan, err = h.angelus.topology().Check(ctx, by, asked)
		if err != nil {
			return nil, deleteSetChanged(err)
		}
	}
	if err := h.refuseUnreadableBoxes(h.withoutUnboundForms(orSelf(plan.Delete, id))); err != nil {
		return nil, err
	}
	var working []string
	for _, n := range orSelf(plan.Delete, id) {
		if f := h.angelus.Registry.Get(n); f != nil && f.Info().State != "idle" {
			working = append(working, n)
		}
	}
	if h.angelus.Registry.Get(id) != nil {
		if err := h.angelus.Registry.Kill(id); err != nil {
			return nil, err
		}
	}

	// Unconditional: a hibernated aria has no live agent and still owns running children.
	if n := h.killSessions(id); n > 0 {
		slog.Info("killed aria sessions", "id", id, "sessions", n)
	}
	for _, n := range plan.Delete {
		if n != id {
			h.stopAria(n)
		}
	}

	var removed []string
	if h.angelus.Backend != nil {
		asked.Delete, asked.Moves = plan.Delete, plan.Moves
		applied, err := h.angelus.topology().Apply(ctx, by, asked)
		var partly *hierarchy.PartlyGoneError
		if errors.As(err, &partly) {
			for _, n := range partly.Gone {
				h.stopAria(n)
			}
			h.forgetDeleted(partly.Gone)
			slog.Warn("a delete was finished in part", "id", id, "op", asked.Op.String(), "gone", partly.Gone, "spared", partly.Spared, "err", partly.Err)
			if cut := intersect(partly.Spared, working); len(cut) > 0 {
				err = fmt.Errorf("%w; the running turn of %s was cut", err, strings.Join(cut, ", "))
			}
		}
		if err != nil {
			return nil, deleteSetChanged(err)
		}
		removed = orSelf(applied.Delete, id)
		h.forgetDeleted(applied.Delete)
	}

	// The endpoint outlives the agent, not the aria; this EOF must not happen on hibernate.
	for _, n := range orSelf(removed, id) {
		if hb := h.angelus.Hubs.drop(n); hb != nil {
			hb.Close()
		}
	}

	slog.Info("killed figaro", "id", id, "op", asked.Op.String(), "taken", removed)
	return removed, nil
}

func (h *handlers) forgetDeleted(ids []string) {
	for _, n := range ids {
		h.angelus.held.release(n)
		if err := h.angelus.Spool.Remove(n); err != nil {
			slog.Warn("spool remove", "id", n, "err", err)
		}
	}
}

func intersect(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(id string) bool { return !slices.Contains(b, id) })
}

func mintedBy(ctx context.Context) store.BirthOption {
	return store.MintedBy(authz.PrincipalText(authz.PrincipalOf(ctx)))
}

func orSelf(ids []string, id string) []string {
	if len(ids) == 0 {
		return []string{id}
	}
	return ids
}

func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, id := range a {
		seen[id]++
	}
	for _, id := range b {
		if seen[id] == 0 {
			return false
		}
		seen[id]--
	}
	return true
}
