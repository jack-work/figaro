package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/cmdkit"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk"
)

const (
	succeedHeadTurn  = 0
	succeedEmptyTurn = "empty"
	succeedNoRoomTTL = 10 * time.Minute
	succeedLingerKey = "succession-policy.linger"
	succeededPrefix  = "SUCCEEDED: "

	abdicateRetire = "retire"
	abdicateLinger = "linger"
)

type succeedPlan struct {
	role       string
	successor  string
	turn       uint64
	fresh      bool
	ttl        time.Duration
	latest     time.Duration
	abdication string
	roleWindow bool
	fromConfig bool
	title      string
	prompt     string
	stay       bool
	dress      dressing
	studies    rpc.ForkStudies
}

type succeedReport struct {
	retiredByFork bool
	retireTTL     time.Duration
	Role          string   `json:"role"`
	Predecessor   string   `json:"predecessor"`
	Mantra        string   `json:"predecessor_mantra,omitempty"`
	Successor     string   `json:"successor,omitempty"`
	Forked        bool     `json:"forked,omitempty"`
	Fresh         bool     `json:"fresh,omitempty"`
	Turn          uint64   `json:"turn,omitempty"`
	DemotedUnder  string   `json:"demoted_under,omitempty"`
	Prompted      bool     `json:"prompted"`
	Steered       bool     `json:"steered,omitempty"`
	Cast          bool     `json:"cast"`
	OtherRoles    []string `json:"other_roles,omitempty"`
	Recast        []string `json:"recast,omitempty"`
	LeftAlone     []string `json:"left_alone,omitempty"`
	Dropped       bool     `json:"dropped"`
	Abdication    string   `json:"abdication,omitempty"`
	TTL           string   `json:"ttl,omitempty"`
	Killed        bool     `json:"killed,omitempty"`
	Abdicated     bool     `json:"abdicated"`
	FailedAt      string   `json:"failed_at,omitempty"`
	Error         string   `json:"error,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

func (r *succeedReport) warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func (r *succeedReport) fail(step string, err error) error {
	r.FailedAt, r.Error = step, err.Error()
	return fmt.Errorf("succeed: %s: %w", step, err)
}

const succeedKillRetireTTL = time.Minute

func forkRetireTTL(plan succeedPlan) (time.Duration, bool) {
	if plan.abdication != abdicateRetire {
		return 0, false
	}
	if plan.ttl == 0 {
		return succeedKillRetireTTL, true
	}
	if plan.ttl > rpc.MaxAbdicationTTL {
		return 0, false
	}
	return plan.ttl, true
}

func refuseUnboundedRetire(plan succeedPlan) error {
	if plan.abdication != abdicateRetire || plan.ttl <= rpc.MaxAbdicationTTL || daemonLacks(rpc.CapForkSucceed) {
		return nil
	}
	return fmt.Errorf("--ttl %s: a retiring succession reaps its predecessor within %s, the bound the daemon admits it past the child limits for; use a shorter --ttl, or --linger for a longer window", shortDuration(plan.ttl), rpc.MaxAbdicationTTL)
}

func (p succeedPlan) abdicationWritesLifetime() bool {
	return p.ttl > 0 && (p.abdication == abdicateLinger || daemonLacks(rpc.CapForkSucceed))
}

func (p succeedPlan) windowName() string {
	switch {
	case p.abdication == abdicateRetire:
		return "--ttl " + shortDuration(p.ttl)
	case p.fromConfig:
		return "the default linger " + shortDuration(p.ttl)
	case p.roleWindow:
		return fmt.Sprintf("the role's %s %s", succeedLingerKey, shortDuration(p.ttl))
	}
	return "--linger " + shortDuration(p.ttl)
}

func refuseLengthenedLifetime(plan succeedPlan, pred string, board form.Snapshot, createdAt int64, caller string, now time.Time) error {
	if caller == "" || plan.ttl <= 0 || plan.fromConfig {
		return nil
	}
	raw, ok := board.Get(store.SystemTTLKey)
	if !ok {
		return nil
	}
	held := form.ScalarString(raw)
	end, _ := store.ParseTTL(store.TTLFromRetirement(createdAt, plan.ttl, now))
	shortens, err := form.LifetimeShortens(held, store.TTLFromRetirement(createdAt, plan.ttl, now.Add(succeedTimeout)))
	if err != nil {
		return fmt.Errorf("%s cannot be checked against the system.ttl %s of %s (%v), and the tools of figaro %s only shorten a lifetime, so that last step would be refused; nothing moved. Have the owner set a valid system.ttl on it first",
			plan.windowName(), raw, ariaName(pred), err, ariaName(caller))
	}
	if shortens {
		return nil
	}
	return fmt.Errorf("%s would end %s about %s after its birth, not before its system.ttl %s with %s to spare, and the tools of figaro %s only shorten a lifetime, so that last step would be refused; nothing moved. Retire it within its lifetime with --ttl, or have the owner lengthen its system.ttl first",
		plan.windowName(), ariaName(pred), shortDuration(end), held, shortDuration(succeedTimeout), ariaName(caller))
}

func lifetimeRefusal(ctx context.Context, acli *sdk.Angelus, plan succeedPlan, pred *rpc.FigaroInfoResponse) error {
	caller := rpc.CallerFromEnv()
	if caller == "" {
		return nil
	}
	f, err := acli.Form(ctx, pred.ID)
	if err != nil {
		return fmt.Errorf("the board of %s cannot be read to check its lifetime: %w", ariaName(pred.ID), err)
	}
	return refuseLengthenedLifetime(plan, pred.ID, f.Snapshot, pred.CreatedAt, caller, time.Now())
}

func bornLifetimeNote(ctx context.Context, acli *sdk.Angelus, successor string) string {
	born, err := acli.Form(ctx, successor)
	if err != nil {
		return ""
	}
	v := born.Snapshot.Lookup(store.SystemTTLKey)
	if v == nil {
		return ""
	}
	if d, err := store.ParseTTL(*v); err != nil || d <= 0 {
		return ""
	}
	return fmt.Sprintf("%s is born with system.ttl %s, the seat's lifetime: it is reaped that long after its birth unless the owner sets system.ttl 0 on it", ariaName(successor), *v)
}

func seatedSuccessorOf(ctx context.Context, acli *sdk.Angelus, source string) string {
	listing, err := acli.ListGlobal(ctx)
	if err != nil {
		return ""
	}
	var src *rpc.FigaroInfoResponse
	for i := range listing.Figaros {
		if listing.Figaros[i].ID == source {
			src = &listing.Figaros[i]
		}
	}
	if src == nil || src.RetiredAt == 0 || src.Present == "" {
		return ""
	}
	for _, f := range listing.Figaros {
		if f.ID != src.Present {
			continue
		}
		if f.RetiredAt != 0 || f.ReapedAt != 0 {
			return ""
		}
		snap, err := acli.Form(ctx, f.ID)
		if err != nil {
			return ""
		}
		var from string
		if raw, ok := form.RuntimeGet(snap.Snapshot, form.ForkedFromKey); ok && json.Unmarshal(raw, &from) == nil && from == source {
			return f.ID
		}
	}
	return ""
}

func (r *succeedReport) adoptSeatedSuccessor(acli *sdk.Angelus, source string, retireTTL time.Duration, turn uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if found := seatedSuccessorOf(ctx, acli, source); found != "" {
		r.Successor, r.Forked, r.Turn = found, true, turn
		r.retiredByFork, r.retireTTL = true, retireTTL
	}
}

func (r *succeedReport) discardFork(ctx context.Context, acli *sdk.Angelus, cause error) error {
	if !r.Forked {
		return cause
	}
	if _, err := acli.Kill(ctx, rpc.KillRequest{FigaroID: r.Successor}); err != nil {
		return fmt.Errorf("%w; the fork %s it left could not be killed: %v", cause, ariaName(r.Successor), err)
	}
	gone := ariaName(r.Successor)
	r.Forked, r.Successor = false, ""
	return fmt.Errorf("%w; the successor %s minted for it is killed, a new try mints another", cause, gone)
}

func parseSucceedPlan(role, successor, turn, ttl, linger, title, prompt string) (succeedPlan, error) {
	p := succeedPlan{role: role, successor: successor, title: title, prompt: prompt, fresh: successor == "", abdication: abdicateRetire}
	if strings.TrimSpace(role) == "" {
		return p, errors.New("name the role: succeed <@role> -- <prompt>")
	}
	if strings.TrimSpace(prompt) == "" {
		return p, errors.New("the succession prompt must follow `--`")
	}
	if turn != "" && successor != "" {
		return p, errors.New("--turn picks what the successor keeps; --successor names an aria that already exists. Pass one")
	}
	if turn != "" && turn != succeedEmptyTurn {
		at, err := parseTurnCoord(turn, turn)
		if err != nil || at.hasNode {
			return p, fmt.Errorf("--turn %q: want empty, a turn number (1 or more), or head", turn)
		}
		p.turn, p.fresh = at.turn, false
	}
	if ttl != "" && linger != "" {
		return p, errors.New("--ttl retires the predecessor at once; --linger keeps it answering for a while. Pass one")
	}
	switch {
	case ttl != "":
		d, err := store.ParseTTL(ttl)
		if err != nil || d < 0 {
			return p, fmt.Errorf("--ttl %q: want a duration (0, 10m, 6h, 2d)", ttl)
		}
		p.ttl = d
	case linger != "":
		d, err := lingerWindow(linger)
		if err != nil {
			return p, fmt.Errorf("--linger %q: %w", linger, err)
		}
		p.ttl, p.abdication = d, abdicateLinger
	default:
		p.roleWindow, p.fromConfig, p.abdication = true, true, abdicateLinger
		p.ttl = (*config.Loaded)(nil).SucceededIdle()
	}
	p.latest = (*config.Loaded)(nil).SucceededMax()
	return p, nil
}

func lingerWindow(text string) (time.Duration, error) {
	d, err := store.ParseTTL(text)
	switch {
	case err != nil || d < 0:
		return 0, errors.New("want a duration (10m, 6h, 2d)")
	case d == 0:
		return 0, errors.New("a linger has a window; --ttl 0 kills the predecessor at once")
	}
	return d, nil
}

func (p *succeedPlan) windowFromRole(roleBoard form.Snapshot) error {
	if !p.roleWindow {
		return nil
	}
	v := roleBoard.Lookup(succeedLingerKey)
	if v == nil || *v == "" {
		return nil
	}
	d, err := lingerWindow(*v)
	if err != nil {
		return fmt.Errorf("the role's %s %q: %w", succeedLingerKey, *v, err)
	}
	p.ttl, p.abdication, p.fromConfig = d, abdicateLinger, false
	return nil
}

func (p *succeedPlan) windowFromConfig(loaded *config.Loaded) {
	if idle := loaded.SucceededIdle(); p.fromConfig && idle > 0 {
		p.ttl = idle
	}
	p.latest = loaded.SucceededMax()
}

func succeedPlanFrom(ctx *cmdkit.RunContext) (succeedPlan, error) {
	role, prompt := splitPromptArgs(ctx.Args, ctx.AfterSeparator)
	if len(role) > 1 {
		return succeedPlan{}, fmt.Errorf("succeed: one role, got %v (the prompt goes after --)", role)
	}
	plan, err := parseSucceedPlan(first(role), ctx.Flag("successor"), ctx.Flag("turn"), ctx.Flag("ttl"),
		ctx.Flag("linger"), ctx.Flag("title"), prompt)
	if err != nil {
		return plan, fmt.Errorf("succeed: %w", err)
	}
	loaded, _ := ctx.Extra.(*config.Loaded)
	plan.windowFromConfig(loaded)
	plan.stay = ctx.BoolFlag("stay")
	plan.studies = rpc.ForkStudiesLive
	if ctx.BoolFlag("no-studies") {
		if plan.successor != "" {
			return plan, errors.New("succeed: --no-studies shapes the fork; --successor names a figaro that already exists and keeps its own studies")
		}
		plan.studies = rpc.ForkStudiesAtCut
		if plan.fresh {
			plan.studies = rpc.ForkStudiesNone
		}
	}
	dress, err := parseDress(ctx.Flag("outfit"), ctx.Flag("set"), ctx.Flag("delete"))
	if err != nil {
		return plan, fmt.Errorf("succeed: %w", err)
	}
	if !dress.IsEmpty() && plan.successor != "" {
		return plan, errors.New("succeed: --outfit, --set and --delete dress the fork; --successor names an aria that already exists, so dress it there (figaro set, or a prompt with -O)")
	}
	plan.dress = dress
	return plan, nil
}

type succeedParties struct {
	role, predecessor, successor *rpc.FigaroInfoResponse
	otherRoles                   []string
}

func succeedAssert(ctx context.Context, acli *sdk.Angelus, plan succeedPlan) (succeedParties, error) {
	var p succeedParties
	roleID, err := endpointID(ctx, acli, plan.role)
	if err != nil {
		return p, fmt.Errorf("role %s: %w", plan.role, err)
	}
	successorID := ""
	if plan.successor != "" {
		if successorID, err = endpointID(ctx, acli, plan.successor); err != nil {
			return p, fmt.Errorf("successor %s: %w", plan.successor, err)
		}
	}
	listing, err := acli.ListGlobal(ctx)
	if err != nil {
		return p, fmt.Errorf("list: %w", err)
	}
	row := func(id string) *rpc.FigaroInfoResponse {
		for i := range listing.Figaros {
			if listing.Figaros[i].ID == id {
				return &listing.Figaros[i]
			}
		}
		return nil
	}
	if p.role = row(roleID); p.role == nil || !isFormRow(p.role) {
		return p, fmt.Errorf("%s is not a role (an unbound form carrying target-aria)", plan.role)
	}
	target := p.role.TargetAria
	if target == "" {
		if f, ferr := acli.Form(ctx, roleID); ferr == nil {
			target = roleTargetOf(p.role, f.Snapshot)
		}
	}
	if target == "" {
		return p, fmt.Errorf("%s targets no aria; cast one into it instead: figaro cast <aria> %s", ariaName(roleID), ariaName(roleID))
	}
	if p.predecessor = row(target); p.predecessor == nil || isFormRow(p.predecessor) {
		return p, fmt.Errorf("%s targets %s, which does not exist", ariaName(roleID), ariaName(target))
	}
	if p.predecessor.ReapedAt != 0 {
		return p, fmt.Errorf("%s targets %s, which was reaped", ariaName(roleID), ariaName(target))
	}
	for _, f := range listing.Figaros {
		if f.ID != roleID && f.TargetAria == target {
			p.otherRoles = append(p.otherRoles, f.ID)
		}
	}
	if p.predecessor.RetiredAt != 0 && successorID == "" {
		return p, fmt.Errorf("%s targets %s, which is retired and cannot be forked; name a --successor", ariaName(roleID), ariaName(target))
	}
	if successorID == "" {
		return p, nil
	}
	if successorID == target {
		return p, fmt.Errorf("%s already targets %s", ariaName(roleID), ariaName(target))
	}
	if p.successor = row(successorID); p.successor == nil || isFormRow(p.successor) {
		return p, fmt.Errorf("successor %s is not an aria", plan.successor)
	}
	if p.successor.RetiredAt != 0 || p.successor.ReapedAt != 0 {
		return p, fmt.Errorf("successor %s is retired or reaped and takes no prompts", ariaName(successorID))
	}
	return p, nil
}

func (p succeedPlan) birth() ([]string, *rpc.FormPatch) {
	patch := p.dress.patch
	if p.title == "" {
		return p.dress.names, patch
	}
	title := mantraPatch(p.title)
	if patch == nil {
		return p.dress.names, title
	}
	merged := form.Merge(*patch, *title)
	return p.dress.names, &merged
}

func mantraPatch(m string) *rpc.FormPatch {
	raw, _ := json.Marshal(m)
	p := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": raw}, nil)
	return &p
}

func succeededMantra(m string) string {
	if strings.HasPrefix(m, succeededPrefix) {
		return m
	}
	return succeededPrefix + m
}

func abdicationPatch(plan succeedPlan, mantra string, createdAt int64, now time.Time) rpc.FormPatch {
	patch := form.Build(form.Snapshot{}, nil, nil)
	if plan.abdication == abdicateRetire {
		patch = retirePatch(dressing{}, false)
	}
	raw, _ := json.Marshal(succeededMantra(mantra))
	set := map[string]json.RawMessage{"mantra": raw}
	set[store.SystemTTLKey], _ = json.Marshal(store.TTLFromRetirement(createdAt, plan.ttl, now))
	if plan.abdication == abdicateLinger {
		set[store.SystemKeepaliveKey], _ = json.Marshal(plan.ttl.String())
		if plan.latest >= plan.ttl {
			set[store.SystemTTLMaxKey], _ = json.Marshal(store.TTLFromRetirement(createdAt, plan.latest, now))
		}
	}
	return form.Merge(patch, form.Build(form.Snapshot{}, set, nil))
}

func (p succeedPlan) abdicate(ctx context.Context, a *sdk.Aria, patch rpc.FormPatch) (kept []string, err error) {
	if p.abdication != abdicateLinger || rpc.CallerFromEnv() == "" {
		_, err = a.Set(ctx, patch, 0)
		return nil, err
	}
	for _, e := range patch.Entries() {
		one := form.Build(form.Snapshot{}, map[string]json.RawMessage{e.Key: e.New}, nil)
		if _, serr := a.Set(ctx, one, 0); serr != nil {
			if !p.fromConfig && (e.Key == store.SystemTTLKey || e.Key == "mantra") {
				return kept, serr
			}
			kept = append(kept, e.Key)
		}
	}
	return kept, nil
}

type succeedHooks struct {
	progress func(string)
	handover func(succeedReport) error
}

func succeedVerb(ctx context.Context, acli *sdk.Angelus, plan succeedPlan, hooks succeedHooks) (succeedReport, error) {
	progress := hooks.progress
	if progress == nil {
		progress = func(string) {}
	}
	r := succeedReport{}
	if err := needCapability(rpc.CapSeat, "succeed"); err != nil {
		return r, r.fail("assert", err)
	}
	parties, err := succeedAssert(ctx, acli, plan)
	if err != nil {
		return r, r.fail("assert", err)
	}
	if plan.roleWindow {
		f, err := acli.Form(ctx, parties.role.ID)
		if err != nil {
			return r, r.fail("assert", fmt.Errorf("role %s: %w", plan.role, err))
		}
		if err := plan.windowFromRole(f.Snapshot); err != nil {
			return r, r.fail("assert", err)
		}
	}
	r.Abdication = plan.abdication
	if err := refuseUnboundedRetire(plan); err != nil {
		return r, r.fail("assert", err)
	}
	role, old := parties.role.ID, parties.predecessor
	if plan.abdicationWritesLifetime() {
		if err := lifetimeRefusal(ctx, acli, plan, old); err != nil {
			return r, r.fail("assert", err)
		}
	}
	r.Role, r.Predecessor, r.Mantra, r.OtherRoles = role, old.ID, old.Mantra, parties.otherRoles
	if n := len(old.BoundPIDs); n > 0 && plan.ttl > 0 {
		r.warn("%d shell(s) attend %s and hold it from the reap until they move", n, ariaName(old.ID))
	}

	var seated *rpc.SeatResponse
	if parties.successor != nil {
		r.Successor = parties.successor.ID
		if plan.title != "" {
			if err := withAria(r.Successor, func(a *sdk.Aria) error {
				_, err := a.Set(ctx, *mantraPatch(plan.title), 0)
				return err
			}); err != nil {
				return r, r.fail("title", err)
			}
		}
	} else {
		switch {
		case plan.fresh:
			progress(fmt.Sprintf("minting a fresh successor to %s", ariaName(old.ID)))
		case plan.turn == succeedHeadTurn:
			progress(fmt.Sprintf("forking %s at its head", ariaName(old.ID)))
		default:
			progress(fmt.Sprintf("forking %s at turn %d", ariaName(old.ID), plan.turn))
		}
		outfits, patch := plan.birth()
		studies, atCut := succeedStudies(plan.studies)
		if atCut && plan.turn > 0 && !plan.fresh {
			r.warn("the daemon does not report %s: the successor studies only what %s studied at turn %d; restart the daemon to carry its live studies", rpc.CapForkStudies, ariaName(old.ID), plan.turn)
		}
		req := rpc.ForkRequest{FigaroID: old.ID, AtTurn: plan.turn, Fresh: plan.fresh, Outfits: outfits, Patch: patch, Studies: studies, Seat: role}
		if ttl, ok := forkRetireTTL(plan); ok && !daemonLacks(rpc.CapForkSucceed) {
			req.Abdicates, req.RetireTTL = true, ttl
		}
		if daemonLacks(rpc.CapForkSeat) {
			req.Seat, req.Abdicates, req.RetireTTL = "", false, 0
			r.warn("the daemon does not report %s: the successor keeps the route %s was recorded with, not %s's; restart the daemon to dress it from the role", rpc.CapForkSeat, ariaName(old.ID), ariaName(role))
		}
		if err := refuseUnknownFields(req); err != nil {
			return r, r.fail("fork", err)
		}
		out, err := acli.ForkWith(ctx, req)
		if err != nil && plan.fromConfig && strings.Contains(err.Error(), "fanout:") && !daemonLacks(rpc.CapForkSucceed) {
			r.warn("no room for %s to linger (%s): it is retired instead and reaped in %s", ariaName(old.ID), err, shortDuration(succeedNoRoomTTL))
			plan.abdication, plan.ttl, plan.fromConfig = abdicateRetire, succeedNoRoomTTL, false
			r.Abdication = plan.abdication
			req.Abdicates, req.RetireTTL = true, plan.ttl
			out, err = acli.ForkWith(ctx, req)
		}
		if err != nil && req.Abdicates && strings.Contains(err.Error(), rpc.AbdicationNeedsTrunks) {
			if lerr := lifetimeRefusal(ctx, acli, plan, old); lerr != nil {
				return r, r.fail("fork", lerr)
			}
			r.warn("the daemon keeps no trunks, so %s was not retired in the fork: the succession meets the ordinary limits", ariaName(old.ID))
			req.Abdicates, req.RetireTTL = false, 0
			out, err = acli.ForkWith(ctx, req)
		}
		if err != nil {
			if req.Abdicates {
				r.adoptSeatedSuccessor(acli, old.ID, req.RetireTTL, plan.turn)
			}
			return r, r.fail("fork", err)
		}
		r.Successor, r.Forked, r.Fresh, r.Turn = out.Alternative, true, plan.fresh, plan.turn
		r.retiredByFork, r.retireTTL = out.Retired, req.RetireTTL
		seated = out.Seated
		if out.OwnerNote != "" {
			r.warn("%s", out.OwnerNote)
		}
		if moved := dressMovedRoute(ctx, acli, plan.dress, role, r.Successor); moved != "" {
			r.warn("%s", moved)
		}
		if note := bornLifetimeNote(ctx, acli, r.Successor); note != "" {
			r.warn("%s", note)
		}
	}

	seat := seated
	if seat == nil {
		progress(fmt.Sprintf("seating %s in %s's place", ariaName(r.Successor), ariaName(old.ID)))
		var err error
		if seat, err = acli.Seat(ctx, old.ID, r.Successor); err != nil {
			return r, r.fail("place", err)
		}
		if err := seatRefusal(seat, r.Successor, old.ID); err != nil {
			return r, r.fail(seat.FailedAt, r.discardFork(ctx, acli, err))
		}
	}
	dem := seat.Demote
	switch {
	case dem.Parked != nil:
		return r, r.fail("demote", fmt.Errorf("nothing moved yet: the demote waits on %s as proposal %s", dem.Parked.Parent, dem.Parked.ID))
	case dem.Unsupported:
		r.warn("no trunk capability: %s was not demoted, and deleting it takes what is drawn under it", ariaName(old.ID))
	case dem.Under != "" && !dem.Preferred:
		r.warn("%s is not drawn under %s; %s took its place instead", ariaName(r.Successor), ariaName(old.ID), ariaName(dem.Under))
	}
	r.DemotedUnder = dem.Under

	progress("prompting " + ariaName(r.Successor))
	if err := withAria(r.Successor, func(a *sdk.Aria) error {
		_, active, err := a.Qua(ctx, plan.prompt, nil)
		r.Steered = active
		return err
	}); err != nil {
		return r, r.fail("prompt", err)
	}
	r.Prompted = true

	if err := withAria(r.Successor, func(a *sdk.Aria) error {
		_, err := a.Cast(ctx, rpc.CastRequest{FormID: role})
		return err
	}); err != nil {
		return r, r.fail("cast", err)
	}
	r.Cast = true

	for _, other := range r.OtherRoles {
		if holder := roleHolder(ctx, acli, other); holder != "" && holder != old.ID {
			r.warn("%s now targets %s, not %s: left where it is", ariaName(other), ariaName(holder), ariaName(old.ID))
			r.LeftAlone = append(r.LeftAlone, other)
			continue
		}
		if err := withAria(r.Successor, func(a *sdk.Aria) error {
			_, err := a.Cast(ctx, rpc.CastRequest{FormID: other})
			return err
		}); err != nil {
			return r, r.fail("cast "+ariaName(other), err)
		}
		r.Recast = append(r.Recast, other)
	}

	if hooks.handover != nil {
		if err := hooks.handover(r); err != nil {
			r.warn("%s", err)
		}
	}

	if err := withAria(old.ID, func(a *sdk.Aria) error {
		_, err := a.Drop(ctx, role)
		return err
	}); err != nil {
		r.warn("%s still studies %s: %s", ariaName(old.ID), ariaName(role), err)
	} else {
		r.Dropped = true
	}
	for _, other := range append(slices.Clone(r.Recast), r.LeftAlone...) {
		if err := withAria(old.ID, func(a *sdk.Aria) error {
			_, err := a.Drop(ctx, other)
			return err
		}); err != nil {
			r.warn("%s still studies %s: %s", ariaName(old.ID), ariaName(other), err)
		}
	}

	if plan.ttl == 0 {
		progress("killing " + ariaName(old.ID))
		if _, err := acli.Kill(ctx, rpc.KillRequest{FigaroID: old.ID}); err != nil {
			return r, r.fail("kill", err)
		}
		r.Killed, r.Abdicated = true, true
		return r, nil
	}
	r.TTL = shortDuration(plan.ttl)
	abdication := abdicationPatch(plan, old.Mantra, old.CreatedAt, time.Now())
	if r.retiredByFork {
		abdication = *mantraPatch(succeededMantra(old.Mantra))
	}
	if err := withAria(old.ID, func(a *sdk.Aria) error {
		kept, err := plan.abdicate(ctx, a, abdication)
		if len(kept) > 0 {
			r.warn("%s keeps its own %s: the tools of a figaro only shorten a lifetime", ariaName(old.ID), strings.Join(kept, ", "))
		}
		return err
	}); err != nil {
		return r, r.fail("abdicate", err)
	}
	r.Abdicated = true
	return r, nil
}

func seatRefusal(seat *rpc.SeatResponse, successor, predecessor string) error {
	switch {
	case seat.PlaceParked != nil:
		pl := seat.PlaceParked
		return fmt.Errorf("drawing %s under %s waits on %s as proposal %s, so nothing moved; once its holder runs `figaro adopt accept %s %s`, succeed again",
			ariaName(successor), ariaName(predecessor), ariaName(pl.Parent), pl.ID, pl.Parent, pl.ID)
	case seat.FailedAt == "place":
		return fmt.Errorf("%s cannot be drawn under %s, where a forked successor is born, so nothing moved: %s", ariaName(successor), ariaName(predecessor), seat.Error)
	case seat.FailedAt != "":
		return errors.New(seat.Error)
	}
	return nil
}

func splitPromptArgs(args, tail []string) (positional []string, prompt string) {
	return args[:len(args)-len(tail)], strings.Join(tail, " ")
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func withAria(id string, fn func(*sdk.Aria) error) error {
	a, err := sdk.DialAria(ariaAddr(id), nil)
	if err != nil {
		return err
	}
	defer a.Close()
	return fn(a)
}

func killWindowNote(plan succeedPlan) string {
	if plan.ttl != 0 {
		return ""
	}
	return fmt.Sprintf("; with --ttl 0 the window is %s", shortDuration(succeedKillRetireTTL))
}

func (r succeedReport) recovery(plan succeedPlan) []string {
	var out []string
	if r.Successor == "" {
		return nil
	}
	if r.FailedAt == "place" || r.FailedAt == "demote" && r.DemotedUnder == "" {
		if r.Forked {
			return []string{"figaro kill " + r.Successor}
		}
		return nil
	}
	if !r.Prompted {
		out = append(out, fmt.Sprintf("figaro send -f --id %s -- <the succession prompt>", r.Successor))
	}
	if !r.Cast {
		step := fmt.Sprintf("figaro cast %s %s", r.Successor, r.Role)
		if r.retiredByFork {
			step += fmt.Sprintf(" (%s is retired and reaped in %s; until then %s still names it, and after the reap only the owner can cast%s)", ariaName(r.Predecessor), shortDuration(r.retireTTL), ariaName(r.Role), killWindowNote(plan))
		}
		out = append(out, step)
	}
	for _, other := range r.OtherRoles {
		if !slices.Contains(r.Recast, other) && !slices.Contains(r.LeftAlone, other) {
			out = append(out, fmt.Sprintf("figaro cast %s %s", r.Successor, other))
		}
	}
	if !r.Dropped {
		out = append(out, fmt.Sprintf("figaro drop %s %s", r.Predecessor, r.Role))
	}
	if !r.Abdicated {
		if plan.ttl == 0 {
			out = append(out, "figaro kill "+r.Predecessor)
		} else if r.retiredByFork {
			out = append(out, fmt.Sprintf("figaro set %s mantra %q", r.Predecessor, succeededMantra(r.Mantra)))
		} else if plan.abdication == abdicateRetire {
			out = append(out, fmt.Sprintf("figaro retire %s --ttl %s -S mantra=%q", r.Predecessor, shortDuration(plan.ttl), succeededMantra(r.Mantra)))
		} else {
			out = append(out, fmt.Sprintf("figaro set %s mantra %q", r.Predecessor, succeededMantra(r.Mantra)),
				fmt.Sprintf("figaro set %s system.ttl <its age + %s>", r.Predecessor, shortDuration(plan.ttl)))
		}
	}
	return out
}

func (r succeedReport) summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s succeeds %s in %s", ariaName(r.Successor), ariaName(r.Predecessor), ariaName(r.Role))
	for _, other := range r.Recast {
		fmt.Fprintf(&b, ", %s", ariaName(other))
	}
	switch {
	case r.Killed:
		b.WriteString("; predecessor killed")
	case r.Abdication == abdicateLinger:
		fmt.Fprintf(&b, "; predecessor lingers, reaped in %s unless held", r.TTL)
	default:
		fmt.Fprintf(&b, "; predecessor retired, reaped in %s unless held", r.TTL)
	}
	return b.String()
}

func runSucceed(plan succeedPlan, asJSON bool) error {
	ensureAngelus()
	acli, err := sdk.DialAngelus(resolvedEndpoint())
	if err != nil {
		return fmt.Errorf("connect angelus: %w", err)
	}
	defer acli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), succeedTimeout)
	defer cancel()
	progress := func(s string) {
		if !asJSON {
			fmt.Fprintln(stderrw, s)
		}
	}
	r, serr := succeedVerb(ctx, acli, plan, succeedHooks{progress: progress})
	if asJSON {
		_ = json.NewEncoder(stdout).Encode(r)
	}
	for _, w := range r.Warnings {
		fmt.Fprintln(stderrw, "warning: "+w)
	}
	if serr != nil {
		if steps := r.recovery(plan); len(steps) > 0 {
			fmt.Fprintln(stderrw, "the succession stopped partway; to finish it by hand:")
			for _, s := range steps {
				fmt.Fprintln(stderrw, "  "+s)
			}
		}
		return serr
	}
	if !asJSON {
		fmt.Fprintln(stdout, r.summary())
	}
	return nil
}

const succeedTimeout = 2 * time.Minute

func (in *interactiveInput) commandSucceed(args []string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), succeedTimeout)
		defer cancel()
		msg, err := in.succeed(ctx, args)
		if err != nil {
			in.noteErr(wireErrorText(err))
			return
		}
		in.note(msg)
	}()
}

func (in *interactiveInput) succeed(ctx context.Context, args []string) (string, error) {
	rc, err := buildRouter("figaro", in.loaded).Parse("succeed", args)
	if err != nil {
		return "", fmt.Errorf("succeed: %w", err)
	}
	plan, err := succeedPlanFrom(rc)
	if err != nil {
		return "", err
	}
	acli, err := in.angelus()
	if err != nil {
		return "", fmt.Errorf("succeed: %w", err)
	}
	moved := false
	handover := func(r succeedReport) error {
		if r.Predecessor != in.currentID() || (plan.stay && plan.ttl > 0) {
			return nil
		}
		if _, err := in.switchSubject(ctx, r.Successor, true); err != nil {
			return fmt.Errorf("the pager could not follow to %s: %w", ariaName(r.Successor), err)
		}
		moved = true
		return nil
	}
	r, err := succeedVerb(ctx, acli, plan, succeedHooks{progress: in.progress, handover: handover})
	if err != nil {
		if steps := r.recovery(plan); len(steps) > 0 {
			return "", fmt.Errorf("%w; to finish: %s", err, strings.Join(steps, "; "))
		}
		return "", err
	}
	msg := r.summary()
	if len(r.Warnings) > 0 {
		msg += " (" + strings.Join(r.Warnings, "; ") + ")"
	}
	if moved {
		msg += ", attending the successor"
	}
	return msg, nil
}

func succeedStudies(want rpc.ForkStudies) (rpc.ForkStudies, bool) {
	if want == rpc.ForkStudiesLive && daemonLacks(rpc.CapForkStudies) {
		return rpc.ForkStudiesAtCut, true
	}
	return want, false
}

func roleHolder(ctx context.Context, acli *sdk.Angelus, role string) string {
	f, err := acli.Form(ctx, role)
	if err != nil {
		return ""
	}
	raw, ok := f.Snapshot.Get("target-aria")
	if !ok {
		return ""
	}
	var holder string
	if json.Unmarshal(raw, &holder) != nil {
		return ""
	}
	return holder
}

func dressMovedRoute(ctx context.Context, acli *sdk.Angelus, d dressing, role, successor string) string {
	if d.IsEmpty() {
		return ""
	}
	seat, err := acli.Form(ctx, role)
	if err != nil {
		return ""
	}
	born, err := acli.Form(ctx, successor)
	if err != nil {
		return ""
	}
	return routeMoved(dressFlags(d), seat.Snapshot, born.Snapshot)
}

func routeMoved(flags string, seat, born form.Snapshot) string {
	for _, k := range []string{"system.provider", "system.model"} {
		if w := seat.Lookup(k); w != nil {
			if g := born.Lookup(k); g == nil || *g != *w {
				return fmt.Sprintf("%s sets %s; the role names %s", flags, routeText(born), routeText(seat))
			}
		}
	}
	return ""
}

func routeText(snap form.Snapshot) string {
	var parts []string
	for _, k := range []string{"system.provider", "system.model"} {
		if v := snap.Lookup(k); v != nil && *v != "" {
			parts = append(parts, *v)
		}
	}
	if len(parts) == 0 {
		return "no route"
	}
	return strings.Join(parts, "/")
}

func dressFlags(d dressing) string {
	var flags []string
	if len(d.names) > 0 {
		flags = append(flags, "-O "+strings.Join(d.names, ","))
	}
	if d.patch != nil {
		for _, e := range d.patch.Entries() {
			if e.Key != "system.provider" && e.Key != "system.model" {
				continue
			}
			if e.IsRemoval() {
				flags = append(flags, "-D "+e.Key)
			} else {
				var v string
				if json.Unmarshal(e.New, &v) != nil {
					v = string(e.New)
				}
				flags = append(flags, "-S "+e.Key+"="+v)
			}
		}
	}
	if len(flags) == 0 {
		return "the dress"
	}
	return strings.Join(flags, " ")
}
