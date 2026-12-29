package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jack-work/jkauthz"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/turns"
)

const (
	successionHandoff = "handoff"
	successionRamping = "ramping"

	successionPolicyKey      = "succession-policy"
	successionDefaultHandoff = "handoff"
	successionQuoteCap       = 16 << 10
	successionFailedTTL      = 24 * time.Hour
	successionUnreadHold     = time.Hour
	successionAskAgain       = 5 * time.Minute
	succeededPrefix          = "SUCCEEDED: "
)

type successionRecord struct {
	Old        string   `json:"old"`
	Phase      string   `json:"phase"`
	Successor  string   `json:"successor,omitempty"`
	Roles      []string `json:"roles,omitempty"`
	DeadlineMS int64    `json:"deadline"`
	Purge      bool     `json:"purge,omitempty"`
}

type successions struct {
	run   sync.Mutex
	mu    sync.Mutex
	once  sync.Once
	path  string
	recs  map[string]*successionRecord
	told  map[string]map[string]time.Time
	asked map[string]time.Time
	form  *store.Form
	now   func() time.Time
}

func newSuccessions(path string) *successions {
	return &successions{path: path, recs: map[string]*successionRecord{}, told: map[string]map[string]time.Time{}, asked: map[string]time.Time{}, form: store.NewMemForm(), now: time.Now}
}

func (s *successions) load() {
	s.once.Do(func() {
		if s.path == "" {
			return
		}
		raw, err := os.ReadFile(s.path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Error("successions: read", "path", s.path, "err", err)
			}
			return
		}
		var recs []*successionRecord
		if err := json.Unmarshal(raw, &recs); err != nil {
			slog.Error("successions: decode", "path", s.path, "err", err)
			return
		}
		s.mu.Lock()
		for _, r := range recs {
			s.recs[r.Old] = r
		}
		s.mu.Unlock()
		s.publish()
	})
}

func (s *successions) of(old string) *successionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.recs[old]; r != nil {
		c := *r
		return &c
	}
	return nil
}

func (s *successions) succeededBy(successor string) *successionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.recs {
		if r.Successor == successor && r.Phase == successionRamping {
			c := *r
			return &c
		}
	}
	return nil
}

func (s *successions) all() []successionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]successionRecord, 0, len(s.recs))
	for _, r := range s.recs {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Old < out[j].Old })
	return out
}

func (s *successions) put(r successionRecord) error {
	s.mu.Lock()
	s.recs[r.Old] = &r
	s.mu.Unlock()
	return s.save()
}

func (s *successions) remove(old string) error {
	s.mu.Lock()
	delete(s.recs, old)
	s.mu.Unlock()
	return s.save()
}

func (s *successions) save() error {
	s.publish()
	if s.path == "" {
		return nil
	}
	raw, err := json.Marshal(s.all())
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *successions) publish() {
	keys := map[string]json.RawMessage{}
	put := func(k string, v any) {
		raw, _ := json.Marshal(v)
		keys[k] = raw
	}
	for _, r := range s.all() {
		base := "items." + r.Old + "."
		put(base+"phase", r.Phase)
		put(base+"deadline", r.DeadlineMS)
		if r.Successor != "" {
			put(base+"successor", r.Successor)
		}
		if len(r.Roles) > 0 {
			put(base+"roles", r.Roles)
		}
	}
	cur, _ := s.form.Snapshot()
	next := form.Snapshot{}.Apply(form.Build(form.Snapshot{}, keys, nil))
	if patch := next.Diff(cur); !patch.IsIdentity() {
		_, _, _ = s.form.ApplyEffect(patch, 0)
	}
}

func (h *handlers) successionsForm() *store.Form {
	if h.succ == nil {
		return nil
	}
	return h.succ.form
}

type successionParty interface {
	SubmitSuccessionPrompt(from, text string, handoff bool) error
	ApplySuccession(patch form.Patch) error
	RetireSucceeded(ttl time.Duration, mantra string) error
	Drop(formID string) ([]string, error)
}

func (h *handlers) ownerContext() context.Context {
	ctx := authz.WithSubject(context.Background(), jkauthz.Subject{Principal: h.angelus.owner()})
	return authz.WithEndpoint(ctx, authz.EndpointLocal)
}

func (h *handlers) successionParty(ctx context.Context, id string) (successionParty, error) {
	f, err := h.restoreOrSeat(ctx, id, "succession")
	if err != nil {
		return nil, err
	}
	if seat, ok := f.(figaro.HeldSeat); ok {
		return heldParty{HeldSeat: seat, backend: h.angelus.Backend}, nil
	}
	p, ok := f.(successionParty)
	if !ok {
		return nil, fmt.Errorf("%s takes no succession", id)
	}
	return p, nil
}

func (h *handlers) turnEnded(e figaro.TurnEnd) {
	h.angelus.touch(e.ID, time.Now())
	h.succ.load()
	if h.succ.succeededBy(e.ID) == nil && h.succ.of(e.ID) == nil && !e.AtThreshold() {
		return
	}
	h.angelus.Go("succession", func() { h.advanceSuccession(e) })
}

func (s *successions) firstTurnEnded(e figaro.TurnEnd) {
	rec := s.succeededBy(e.ID)
	if rec == nil || e.Failed || rec.DeadlineMS == 0 {
		return
	}
	rec.DeadlineMS = 0
	if err := s.put(*rec); err != nil {
		slog.Error("succession: record that the successor's first turn has ended", "aria", rec.Old, "err", err)
	}
}

func (h *handlers) pausedByTheStop(rec successionRecord, step string) bool {
	if !h.angelus.stopping() {
		return false
	}
	slog.Info("succession paused by the stop", "aria", rec.Old, "phase", rec.Phase, "successor", rec.Successor, "before", step)
	return true
}

func (h *handlers) advanceSuccession(e figaro.TurnEnd) {
	h.succ.run.Lock()
	defer h.succ.run.Unlock()
	ctx := h.ownerContext()
	if rec := h.succ.succeededBy(e.ID); rec != nil {
		first := rec.DeadlineMS != 0
		if first && e.Failed {
			h.failSuccession(ctx, *rec, fmt.Sprintf("the first turn of successor %s failed: %s", e.ID, e.Reason))
			return
		}
		h.succ.firstTurnEnded(e)
		h.completeSuccession(ctx, *rec)
		if first {
			return
		}
	}
	if rec := h.succ.of(e.ID); rec != nil {
		if rec.Phase != successionHandoff || !e.Handoff {
			return
		}
		if e.Failed {
			h.failSuccession(ctx, *rec, "the final handoff turn failed: "+e.Reason)
			return
		}
		h.mintSuccessor(ctx, *rec)
		return
	}
	if e.AtThreshold() {
		h.beginSuccession(ctx, e)
	}
}

type heldRole struct {
	id, name, handoff, outfit string
	route                     map[string]json.RawMessage
}

func nested(snap form.Snapshot, table, field string) string {
	if v := snap.Lookup(table + "." + field); v != nil {
		return *v
	}
	raw, ok := snap.Get(table)
	if !ok {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(fields[field], &s)
	return s
}

type unreadForm struct {
	id  string
	err error
}

func (u unreadForm) damaged() bool {
	var path *fs.PathError
	var errno syscall.Errno
	return !store.IsTheWholeStores(u.err) && !errors.As(u.err, &path) && !errors.As(u.err, &errno)
}

func (h *handlers) rolesHeldBy(id string) (out []heldRole, unread []unreadForm) {
	b := h.angelus.Backend
	for _, f := range b.Forms() {
		snap, err := b.FormState(f.ID)
		if err != nil {
			if target := h.indexedRoleTarget(f.ID); target == "" || target == id {
				unread = append(unread, unreadForm{f.ID, err})
			}
			continue
		}
		if v := snap.Lookup("target-aria"); v == nil || *v != id {
			continue
		}
		r := heldRole{id: f.ID, outfit: nested(snap, successionPolicyKey, "outfit"), route: seatRoute(snap)}
		for _, k := range []string{"name", "role-name"} {
			if v := snap.Lookup(k); v != nil && r.name == "" {
				r.name = *v
			}
		}
		key := nested(snap, successionPolicyKey, "handoff-key")
		if key == "" {
			key = successionDefaultHandoff
		}
		if v := snap.Lookup(key); v != nil {
			r.handoff = *v
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	sort.SliceStable(unread, func(i, j int) bool {
		return h.indexedRoleTarget(unread[i].id) == id && h.indexedRoleTarget(unread[j].id) != id
	})
	return out, unread
}

func (h *handlers) indexedRoleTarget(formID string) string {
	roles, _ := h.angelus.roles()
	return roles.forms[formID]
}

func successorOutfit(roles []heldRole) (string, error) {
	outfit, from := "", ""
	for _, r := range roles {
		switch {
		case r.outfit == "" || r.outfit == outfit:
		case outfit == "":
			outfit, from = r.outfit, r.id
		default:
			return "", fmt.Errorf("roles disagree on the successor's outfit: %s wants %q, %s wants %q", from, outfit, r.id, r.outfit)
		}
	}
	return outfit, nil
}

func describeRoles(roles []heldRole) string {
	if len(roles) == 0 {
		return "You hold no role."
	}
	var b strings.Builder
	for _, r := range roles {
		fmt.Fprintf(&b, "\n- %s", r.id)
		if r.name != "" {
			fmt.Fprintf(&b, " (%s)", r.name)
		}
		if r.handoff != "" {
			fmt.Fprintf(&b, ": handoff at %s", r.handoff)
		} else {
			b.WriteString(": no handoff key set; write one and set it on the role")
		}
	}
	return "Roles:" + b.String()
}

func roleIDs(roles []heldRole) []string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = r.id
	}
	return out
}

func (h *handlers) retirementOf(id string) (store.Retirement, form.Snapshot, error) {
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return store.Retirement{}, form.Snapshot{}, fmt.Errorf("the board of %s: %w", id, err)
	}
	r, _ := store.RetirementOf(snap)
	return r, snap, nil
}

func (h *handlers) beginSuccession(ctx context.Context, e figaro.TurnEnd) {
	r, snap, err := h.retirementOf(e.ID)
	if err != nil {
		h.putOffSuccession(ctx, e.ID, e.Retirement, []unreadForm{{e.ID, err}})
		return
	}
	if snap.Has(store.SystemSuccessionFailedKey) || store.RetiredIn(snap) {
		return
	}
	rec := successionRecord{Old: e.ID, Phase: successionHandoff}
	roles, unread := h.rolesHeldBy(e.ID)
	h.succ.forgetWhatReads(e.ID, unread)
	if waits := slices.DeleteFunc(slices.Clone(unread), func(u unreadForm) bool { return h.heldLongEnough(e.ID, u) }); len(waits) > 0 {
		h.putOffSuccession(ctx, e.ID, r, waits)
		return
	}
	delete(h.succ.told, e.ID)
	if len(unread) > 0 {
		slog.Warn("succession: goes on without forms that cannot be read", "aria", e.ID, "forms", unreadIDs(unread))
		h.pageSuccession(ctx, e.ID, r, fmt.Sprintf("figaro %s hands over now, though these forms still cannot be read:%s\n%s", e.ID, describeUnread(unread), passedOverNote))
	}
	rec.Roles = roleIDs(roles)
	if _, err := successorOutfit(roles); err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	if _, err := successorRoute(roles); err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	for _, r := range roles {
		if err := store.RequireCastTarget(h.angelus.Backend, r.id); err != nil {
			h.failSuccession(ctx, rec, fmt.Sprintf("role %s cannot be cast: %s", r.id, err))
			return
		}
	}
	old, err := h.successionParty(ctx, e.ID)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	if h.pausedByTheStop(rec, "the final handoff prompt") {
		return
	}
	rec.DeadlineMS = h.succ.now().Add(e.Retirement.SuccessionTimeout()).UnixMilli()
	if err := h.succ.put(rec); err != nil {
		h.failSuccession(ctx, rec, "record the succession: "+err.Error())
		return
	}
	text := fmt.Sprintf("Your context reached its retirement threshold (%d of %d input tokens). This is your final turn: write your handoff now and start nothing new. "+
		"If you were not yet told to start handing over, this is that notice too.\n%s\n"+
		"When this turn ends a successor is minted, cast into your roles and shown your last %d turns. You retire when its first turn ends.",
		e.Used, e.Threshold, describeRoles(roles), e.Retirement.QuotedTurns())
	if err := old.SubmitSuccessionPrompt(successionSender, text, true); err != nil {
		h.failSuccession(ctx, rec, "the final handoff turn could not be queued: "+err.Error())
		return
	}
	slog.Info("succession began", "aria", e.ID, "roles", rec.Roles, "context", e.Used, "threshold", e.Threshold)
}

const successionSender = "figaro"

func copied(snap form.Snapshot, keys map[string]json.RawMessage, names ...string) {
	for _, k := range names {
		if raw, ok := snap.Get(k); ok && string(raw) != "null" {
			keys[k] = raw
		}
	}
}

func (h *handlers) carriedScopes(old string, snap form.Snapshot) (json.RawMessage, bool, error) {
	if p := h.angelus.Policies; p != nil {
		scopes, narrowed, held, err := p.SuccessorScopes(old)
		if !held {
			return nil, false, errors.New("its effective scopes are not held here")
		}
		if err != nil {
			return nil, false, err
		}
		if narrowed {
			raw, err := json.Marshal(scopes.Strings())
			return raw, true, err
		}
	}
	raw, ok, err := form.OwnScopes(snap)
	return raw, ok, err
}

func (h *handlers) carriedToSuccessor(old string, snap form.Snapshot) (map[string]json.RawMessage, error) {
	keys := map[string]json.RawMessage{}
	copied(snap, keys, store.SystemRetirementKey, "system.sandbox", "system.tools", form.FanoutMaxChildrenKey, form.FanoutMintKey, form.ChildPolicyKey)
	scopes, narrowed, err := h.carriedScopes(old, snap)
	if err != nil {
		return nil, errors.New("read the predecessor's scopes: " + err.Error())
	}
	if narrowed {
		keys[form.ScopesKey] = scopes
	}
	return keys, nil
}

func (h *handlers) mintSuccessor(ctx context.Context, rec successionRecord) {
	if h.pausedByTheStop(rec, "mint") {
		return
	}
	r, snap, err := h.retirementOf(rec.Old)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	roles, unread := h.rolesHeldBy(rec.Old)
	for _, u := range unread {
		if store.IsTheWholeStores(u.err) {
			h.failSuccession(ctx, rec, fmt.Sprintf("the store cannot read its forms now: %s", withoutPath(u.err)))
			return
		}
		if h.indexedRoleTarget(u.id) == rec.Old || slices.Contains(rec.Roles, u.id) {
			h.failSuccession(ctx, rec, fmt.Sprintf("role %s cannot be read: %s", u.id, u.err))
			return
		}
	}
	rec.Roles = roleIDs(roles)
	outfit, err := successorOutfit(roles)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	route, err := successorRoute(roles)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	keys, err := h.carriedToSuccessor(rec.Old, snap)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	keys[store.SystemTTLKey] = json.RawMessage(`"0"`)
	if outfit == "" {
		if v := snap.Lookup("system.outfit_name"); v != nil {
			outfit = *v
		}
	}
	box, err := h.successorBox(rec.Old, snap, outfit)
	if err != nil {
		h.failSuccession(ctx, rec, err.Error())
		return
	}
	if box != "" {
		keys["system.sandbox"], _ = json.Marshal(box)
	}
	carried, drops := routeOf(snap)
	for k, v := range carried {
		keys[k] = v
	}
	if seat, alone := seatProviderAlone(route); alone {
		under := ""
		if v := snap.Lookup("system.provider"); v != nil {
			under = *v
		}
		drop, err := orphanedModel(seat, under)
		if err != nil {
			h.failSuccession(ctx, rec, err.Error())
			return
		}
		if drop {
			delete(keys, "system.model")
			drops = append(drops, "system.model")
		}
	}
	for k, v := range route {
		keys[k] = v
	}
	drops = slices.DeleteFunc(drops, func(k string) bool { _, set := keys[k]; return set })
	mantra := ""
	if v := snap.Lookup("mantra"); v != nil {
		mantra = *v
	}
	keys["mantra"], _ = json.Marshal("succeeding " + rec.Old[:min(8, len(rec.Old))] + ": " + mantra)
	patch := form.Build(form.Snapshot{}, keys, drops)
	req := rpc.CreateRequest{Patch: &patch}
	if outfit != "" {
		req.Outfits = strings.Split(outfit, ",")
	}
	if v := snap.Lookup("system.cwd"); v != nil {
		req.Cwd = *v
	}
	minted, err := h.mint(ctx, SuccessorMint{Predecessor: rec.Old, Roles: rec.Roles, Form: snap, Default: req})
	if err != nil {
		h.failSuccession(ctx, rec, "mint the successor: "+err.Error())
		return
	}
	rec.Successor, rec.Purge = minted.ID, minted.PurgePredecessor
	if err := h.succ.put(rec); err != nil {
		slog.Error("succession: record the successor that was minted", "aria", rec.Old, "successor", rec.Successor, "err", err)
	}
	if err := h.placeBeside(ctx, rec.Successor, rec.Old); err != nil {
		h.discardSuccessor(ctx, rec.Successor)
		rec.Successor = ""
		h.failSuccession(ctx, rec, "place the successor under the predecessor's parent: "+err.Error())
		return
	}
	for i, role := range rec.Roles {
		if h.pausedByTheStop(rec, "cast into "+role) {
			if err := h.succ.put(rec); err != nil {
				slog.Error("succession: record the successor minted before the stop", "aria", rec.Old, "successor", rec.Successor, "err", err)
			}
			return
		}
		if err := h.castSuccessor(ctx, rec.Successor, role); err != nil {
			why := fmt.Sprintf("cast into %s refused: %s", role, err)
			if back := h.repoint(ctx, rec.Roles[:i+1], rec.Old); back != "" {
				why += "; " + back
			} else {
				h.discardSuccessor(ctx, rec.Successor)
				rec.Successor = ""
			}
			h.failSuccession(ctx, rec, why)
			return
		}
	}
	rec.Phase = successionRamping
	rec.DeadlineMS = h.succ.now().Add(r.SuccessionTimeout()).UnixMilli()
	if err := h.succ.put(rec); err != nil {
		h.failSuccession(ctx, rec, "record the succession: "+err.Error())
		return
	}
	if h.pausedByTheStop(rec, "the ramp prompt") {
		return
	}
	next, err := h.successionParty(ctx, rec.Successor)
	if err == nil {
		err = next.SubmitSuccessionPrompt(rec.Old, h.rampBrief(rec, r, roles, unread, mantra), false)
	}
	if err != nil {
		h.failSuccession(ctx, rec, "the ramp prompt could not be queued: "+err.Error())
		return
	}
	slog.Info("successor minted and cast", "aria", rec.Old, "successor", rec.Successor, "roles", rec.Roles)
}

type SuccessorMint struct {
	Predecessor string
	Roles       []string
	Form        form.Snapshot
	Default     rpc.CreateRequest
}

type MintedSuccessor struct {
	ID               string
	PurgePredecessor bool
}

type SuccessorMinter func(ctx context.Context, m SuccessorMint) (minted MintedSuccessor, mine bool, err error)

func (h *handlers) mint(ctx context.Context, m SuccessorMint) (MintedSuccessor, error) {
	if minter := h.angelus.SuccessorMinter; minter != nil {
		if minted, mine, err := minter(ctx, m); mine || err != nil {
			if err == nil && minted.ID == "" {
				err = errors.New("the minter claimed the succession and minted nobody")
			}
			return minted, err
		}
	}
	raw, _ := json.Marshal(m.Default)
	out, err := h.create(ctx, raw)
	if err != nil {
		return MintedSuccessor{}, err
	}
	return MintedSuccessor{ID: out.(rpc.CreateResponse).FigaroID}, nil
}

func (h *handlers) castSuccessor(ctx context.Context, successor, role string) error {
	if h.successionCastHook != nil {
		if err := h.successionCastHook(role); err != nil {
			return err
		}
	}
	if _, err := h.castForHub(ctx, successor, rpc.CastRequest{FormID: role}); err != nil {
		return err
	}
	h.logRoleStudies(ctx, role, successor)
	return nil
}

func (h *handlers) logRoleStudies(ctx context.Context, role, holder string) {
	h.dropSeenUnresolved(role, holder)
	_, warnings, going := h.applyRoleStudiesOnce(ctx, role, holder)
	for _, w := range warnings {
		slog.Warn("succession: "+w, "role", role, "holder", holder)
	}
	if len(going) > 0 {
		h.holdStudiesUntilSettled(role, holder, going)
	}
}

func (h *handlers) placeBeside(ctx context.Context, id, sibling string) error {
	topo := h.angelus.topology()
	want, ok := topo.DrawnByHand(sibling)
	if !ok {
		return nil
	}
	if have, _ := topo.Drawn(id); have == want {
		return nil
	}
	return h.place(ctx, id, want)
}

func (h *handlers) pointedAt(roles []string, holder string) []string {
	return slices.DeleteFunc(slices.Clone(roles), func(role string) bool {
		snap, err := h.angelus.Backend.FormState(role)
		if err != nil {
			return false
		}
		v := snap.Lookup("target-aria")
		return v == nil || *v != holder
	})
}

func (h *handlers) discardSuccessor(ctx context.Context, id string) {
	raw, _ := json.Marshal(rpc.KillRequest{FigaroID: id})
	if _, err := h.kill(ctx, raw); err != nil {
		slog.Error("succession: discard the unprompted successor", "successor", id, "err", err)
	}
}

func (h *handlers) repoint(ctx context.Context, roles []string, to string) string {
	var stuck []string
	for _, role := range roles {
		snap, err := h.angelus.Backend.FormState(role)
		if err == nil {
			if v := snap.Lookup("target-aria"); v != nil && *v == to {
				continue
			}
		}
		if _, err := h.castForHub(ctx, to, rpc.CastRequest{FormID: role}); err != nil {
			stuck = append(stuck, fmt.Sprintf("%s (%s)", role, err))
			continue
		}
		h.logRoleStudies(ctx, role, to)
	}
	if len(stuck) == 0 {
		return ""
	}
	return "could not point back at the predecessor: " + strings.Join(stuck, ", ")
}

func (h *handlers) rampBrief(rec successionRecord, r store.Retirement, roles []heldRole, unread []unreadForm, mantra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You succeed figaro %s (%q). It reached its context threshold and retires when this turn of yours ends; until then it still answers. "+
		"This turn is ramp-on only: read in, take over, start no new work.\n", rec.Old, mantra)
	if len(roles) > 0 {
		b.WriteString("You are already cast into its roles. " + describeRoles(roles) + "\n")
	} else {
		b.WriteString("It held no role.\n")
	}
	if len(unread) > 0 {
		fmt.Fprintf(&b, "These forms could not be read:%s\n%s\n", describeUnread(unread), passedOverNote)
	}
	if r.Ramp != "" {
		fmt.Fprintf(&b, "Read %s first and follow it.\n", r.Ramp)
	}
	fmt.Fprintf(&b, "Its last %d turns (prose only; `figaro show %s -n %d` has the rest):\n\n%s",
		r.QuotedTurns(), rec.Old, r.QuotedTurns(), h.lastTurns(rec.Old, r.QuotedTurns()))
	return b.String()
}

func (h *handlers) lastTurns(id string, n int) string {
	log, err := h.angelus.Backend.OpenFigIR(id)
	if err != nil {
		return "(unreadable: " + err.Error() + ")"
	}
	entries := log.Read()
	msgs := make([]message.Message, len(entries))
	for i, e := range entries {
		msgs[i] = e.Payload
	}
	last := turns.StampIDs(msgs)
	var parts []string
	for _, m := range msgs {
		if uint64(n) < last && m.TurnID <= last-uint64(n) {
			continue
		}
		text := turns.Text(m)
		if text == "" || message.IsCeremonial(m) {
			continue
		}
		who := "them"
		if m.Role == message.RoleInput {
			who = "prompt"
		}
		parts = append(parts, fmt.Sprintf("[turn %d, %s]\n%s", m.TurnID, who, text))
	}
	out := strings.Join(parts, "\n\n")
	if len(out) > successionQuoteCap {
		out = "(earlier text cut)\n" + out[len(out)-successionQuoteCap:]
	}
	return out
}

func (h *handlers) completeSuccession(ctx context.Context, rec successionRecord) {
	if h.pausedByTheStop(rec, "retire the predecessor") {
		return
	}
	h.succ.asked[rec.Old] = h.succ.now()
	var unpurged error
	if rec.Purge {
		if unpurged = h.purgePredecessor(ctx, rec); unpurged == nil {
			return
		}
	}
	r, snap, err := h.retirementOf(rec.Old)
	if store.FormGone(err) {
		slog.Warn("succession complete, the predecessor is gone and is not retired", "aria", rec.Old, "successor", rec.Successor)
		h.endSuccession(rec)
		return
	}
	if err != nil {
		h.retireLater(ctx, rec, err)
		return
	}
	old, err := h.successionParty(ctx, rec.Old)
	if err != nil {
		h.retireLater(ctx, rec, err)
		return
	}
	for _, role := range rec.Roles {
		if _, err := old.Drop(role); err != nil {
			slog.Warn("succession: the predecessor still studies a role", "aria", rec.Old, "role", role, "err", err)
		}
	}
	mantra := ""
	if v := snap.Lookup("mantra"); v != nil {
		mantra = *v
	}
	if !strings.HasPrefix(mantra, succeededPrefix) {
		mantra = succeededPrefix + mantra
	}
	if err := old.RetireSucceeded(r.TTL, mantra); err != nil {
		h.retireLater(ctx, rec, err)
		return
	}
	if seat := h.seatInPlaceOf(ctx, rec.Successor, rec.Old, false); seat.FailedAt != "" || seat.Demote.Unsupported || !seat.Demote.Preferred {
		slog.Warn("succession: the successor was not seated in its predecessor's place", "aria", rec.Old, "successor", rec.Successor, "failed_at", seat.FailedAt, "err", seat.Error, "under", seat.Demote.Under)
	}
	h.endSuccession(rec)
	slog.Info("succession complete", "aria", rec.Old, "successor", rec.Successor, "roles", rec.Roles)
	if unpurged != nil {
		h.pageSuccession(ctx, rec.Old, r, fmt.Sprintf(
			"figaro %s handed over to %s but could not be purged, so it is retired and goes with its ttl instead. Reason: %s.",
			rec.Old, rec.Successor, unpurged))
	}
}

const theRetirement = "the retirement"

func (h *handlers) retireLater(ctx context.Context, rec successionRecord, why error) {
	if _, told := h.succ.told[rec.Old][theRetirement]; told {
		return
	}
	h.succ.told[rec.Old] = map[string]time.Time{theRetirement: h.succ.now()}
	slog.Error("succession: the predecessor is not retired yet and is asked again", "aria", rec.Old, "successor", rec.Successor, "err", why)
	h.pageSuccession(ctx, rec.Old, h.retirementToPage(rec), fmt.Sprintf(
		"figaro %s handed over to %s, which holds its roles, but is not retired yet. Reason: %s. It is asked again until it is; this is said once.", rec.Old, rec.Successor, why))
}

func (h *handlers) endSuccession(rec successionRecord) {
	h.handOpenRetirementsOn(rec)
	delete(h.succ.told, rec.Old)
	delete(h.succ.asked, rec.Old)
	if err := h.succ.remove(rec.Old); err != nil {
		slog.Error("succession: forget a finished succession", "aria", rec.Old, "err", err)
	}
}

func (h *handlers) handOpenRetirementsOn(rec successionRecord) {
	for _, open := range h.succ.all() {
		if open.Successor != rec.Old || open.Phase != successionRamping {
			continue
		}
		open.Successor = rec.Successor
		if err := h.succ.put(open); err != nil {
			slog.Error("succession: hand an open retirement on to the next successor", "aria", open.Old, "successor", open.Successor, "err", err)
		}
	}
}

func (h *handlers) retirementToPage(rec successionRecord) store.Retirement {
	r, _, err := h.retirementOf(rec.Old)
	if err != nil && rec.Successor != "" {
		r, _, _ = h.retirementOf(rec.Successor)
	}
	return r
}

func (h *handlers) purgePredecessor(ctx context.Context, rec successionRecord) error {
	raw, _ := json.Marshal(rpc.KillRequest{FigaroID: rec.Old})
	if _, err := h.kill(ctx, raw); err != nil {
		slog.Error("succession: the predecessor could not be purged and is retired instead", "aria", rec.Old, "successor", rec.Successor, "err", err)
		return err
	}
	h.endSuccession(rec)
	slog.Info("succession complete, predecessor purged", "aria", rec.Old, "successor", rec.Successor, "roles", rec.Roles)
	return nil
}

func (h *handlers) failSuccession(ctx context.Context, rec successionRecord, why string) {
	r := h.retirementToPage(rec)
	if rec.Successor != "" {
		if back := h.repoint(ctx, rec.Roles, rec.Old); back != "" {
			why += fmt.Sprintf("; %s; successor %s holds them and stays", back, rec.Successor)
			h.handOpenRetirementsOn(rec)
		} else {
			if next, err := h.successionParty(ctx, rec.Successor); err == nil {
				raw, _ := json.Marshal(successionFailedTTL.String())
				_ = next.ApplySuccession(form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemTTLKey: raw}, nil))
			}
			why += fmt.Sprintf("; successor %s is kept for a day", rec.Successor)
		}
	}
	slog.Error("succession failed: the aria stays unretired", "aria", rec.Old, "successor", rec.Successor, "why", why)
	if old, err := h.successionParty(ctx, rec.Old); err != nil {
		slog.Error("succession: record the failure", "aria", rec.Old, "err", err)
	} else {
		raw, _ := json.Marshal(why)
		if err := old.ApplySuccession(form.Build(form.Snapshot{}, map[string]json.RawMessage{store.SystemSuccessionFailedKey: raw}, nil)); err != nil {
			slog.Error("succession: record the failure", "aria", rec.Old, "err", err)
		}
	}
	if err := h.succ.remove(rec.Old); err != nil {
		slog.Error("succession: forget a failed succession", "aria", rec.Old, "err", err)
	}
	h.pageSuccession(ctx, rec.Old, r, fmt.Sprintf(
		"figaro %s could not hand over at its context threshold and stays unretired, holding %s. Reason: %s. "+
			"It will not try again until %s is unset on its form.",
		rec.Old, orNone(h.pointedAt(rec.Roles, rec.Old)), why, store.SystemSuccessionFailedKey))
}

func (h *handlers) putOffSuccession(ctx context.Context, old string, r store.Retirement, waits []unreadForm) {
	slog.Error("succession put off to the end of the next turn", "aria", old, "unread", len(waits), "first", waits[0].id, "err", waits[0].err)
	news := h.succ.tellOnce(old, waits)
	if len(news) == 0 {
		return
	}
	h.pageSuccession(ctx, old, r, fmt.Sprintf(
		"figaro %s reached its context threshold and could not start to hand over, for these forms cannot be read:%s\n"+
			"It asks again at the end of each turn. Its own board and a form known as its role hold it until they read again; any other form holds it for an hour and is passed over then. "+
			"While the store as a whole cannot open its files, nothing is passed over. This is said once.", old, describeUnread(news)))
}

func (s *successions) tellOnce(old string, waits []unreadForm) (news []unreadForm) {
	if s.told[old] == nil {
		s.told[old] = map[string]time.Time{}
	}
	for _, u := range waits {
		key := tellingOf(u)
		if _, told := s.told[old][key]; !told {
			s.told[old][key] = s.now()
			news = append(news, u)
		}
	}
	return news
}

func (s *successions) forgetWhatReads(old string, unread []unreadForm) {
	maps.DeleteFunc(s.told[old], func(key string, _ time.Time) bool {
		return !slices.ContainsFunc(unread, func(u unreadForm) bool { return key == u.id || key == tellingOf(u) })
	})
}

func withoutPath(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return err
}

const theWholeStore = "the store"

func tellingOf(u unreadForm) string {
	if store.IsTheWholeStores(u.err) {
		return theWholeStore
	}
	return u.id
}

func (h *handlers) heldLongEnough(old string, u unreadForm) bool {
	since, told := h.succ.told[old][u.id]
	return told && !store.IsTheWholeStores(u.err) && h.indexedRoleTarget(u.id) != old && h.succ.now().Sub(since) >= successionUnreadHold
}

const (
	passedOverNote  = "If one of them was a role of the predecessor, it still points there and wants a cast to the successor."
	namedUnreadMost = 5
)

func describeUnread(unread []unreadForm) string {
	var b strings.Builder
	named, more, storeSaid := 0, 0, false
	for _, u := range unread {
		if store.IsTheWholeStores(u.err) {
			if !storeSaid {
				fmt.Fprintf(&b, "\n- the store as a whole cannot open its files now: %s. No form is damaged by that.", withoutPath(u.err))
			}
			storeSaid = true
			continue
		}
		if named == namedUnreadMost {
			more++
			continue
		}
		named++
		fmt.Fprintf(&b, "\n- %s: %s.", u.id, u.err)
		switch {
		case !strings.HasPrefix(u.id, "@"):
		case u.damaged():
			fmt.Fprintf(&b, " Look at it first: figaro state show --id %s; if it is broken, restore or kill it.", u.id)
		default:
			b.WriteString(" Its file could not be read; that says nothing about the form itself.")
		}
	}
	if more > 0 {
		fmt.Fprintf(&b, "\n- and %d more", more)
	}
	return b.String()
}

func unreadIDs(unread []unreadForm) []string {
	ids := make([]string, len(unread))
	for i, u := range unread {
		ids[i] = u.id
	}
	return ids
}

func (h *handlers) pageSuccession(ctx context.Context, old string, r store.Retirement, text string) {
	to, err := h.pageTarget(ctx, old, r)
	if err != nil {
		slog.Error("succession: nobody could be told", "aria", old, "page", text, "err", err)
		return
	}
	p, err := h.successionParty(ctx, to)
	if err == nil {
		err = p.SubmitSuccessionPrompt(old, text, false)
	}
	if err != nil {
		slog.Error("succession: the page was not delivered", "aria", old, "to", to, "page", text, "err", err)
	}
}

func orNone(roles []string) string {
	if len(roles) == 0 {
		return "no role"
	}
	return strings.Join(roles, ", ")
}

func (h *handlers) pageTarget(ctx context.Context, old string, r store.Retirement) (string, error) {
	ref := r.Page
	if ref == "" {
		ref, _ = h.angelus.topology().Drawn(old)
		if ref == "" {
			return "", errors.New("system.retirement.page is unset and the aria is drawn under nothing")
		}
	} else {
		id, err := h.canonicalID(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("system.retirement.page %s: %w", ref, err)
		}
		ref = id
	}
	if snap, err := h.angelus.Backend.FormState(ref); err == nil {
		if v := snap.Lookup("target-aria"); v != nil && *v != "" {
			ref = *v
		}
	}
	if _, ok := h.angelus.Backend.NodeLink(ref); !ok || ref == old {
		return "", fmt.Errorf("%s names nobody to tell", ref)
	}
	if meta, _ := h.angelus.Backend.Meta(ref); meta == nil {
		return "", fmt.Errorf("%s holds no figaro to tell", ref)
	}
	return ref, nil
}

func (h *handlers) sweepSuccessions() {
	h.succ.load()
	now := h.succ.now().UnixMilli()
	for _, rec := range h.succ.all() {
		if rec.DeadlineMS > now {
			continue
		}
		h.succ.run.Lock()
		cur := h.succ.of(rec.Old)
		switch {
		case cur == nil || cur.Phase != rec.Phase || cur.DeadlineMS > now:
		case cur.Phase == successionRamping && cur.DeadlineMS == 0:
			if h.succ.now().Sub(h.succ.asked[cur.Old]) >= successionAskAgain {
				h.completeSuccession(h.ownerContext(), *cur)
			}
		case cur.DeadlineMS != 0:
			what := "the final handoff turn"
			if cur.Phase == successionRamping {
				what = "the successor's first turn"
			}
			h.failSuccession(h.ownerContext(), *cur, what+" did not end before the timeout")
		}
		h.succ.run.Unlock()
	}
}

func SuccessionsPath(stateDir string) string { return filepath.Join(stateDir, "successions.json") }
