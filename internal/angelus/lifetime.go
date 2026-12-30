package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jack-work/jkrpc"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/store"
)

var (
	ErrRetired = errors.New("aria is retired")
	ErrReaped  = errors.New("aria is reaped")
)

type ttlKeeper interface {
	TTLDue(nowMS int64) []store.TTLEntry
	TTLEntryOf(id string) (store.TTLEntry, bool)
	TTLForget(ids ...string)
	DeleteSet(id string) []string
}

type toucher interface {
	Touch(id string, at time.Time)
	LastAccess(id string) int64
}

func (a *Angelus) keepalive() time.Duration { return a.Settings.Keepalive() }

func (a *Angelus) expireTTL() {
	if a.draining() {
		return
	}
	keeper, ok := a.Backend.(ttlKeeper)
	if !ok || a.RemoveAria == nil {
		return
	}
	now := time.Now()
	groups := a.reapedGroups()
	a.planReapedBudget(groups, now)
	for _, g := range groups {
		if a.mayBePastGrace(g, now) {
			a.reclaims().enqueue(g.root)
		}
	}
	a.touchWhatIsOpen(now)
	def := a.keepalive()
	for _, e := range keeper.TTLDue(now.UnixMilli()) {
		if e.ReapedAtMS > 0 {
			continue
		}
		if a.reapsAt(e, def) > now.UnixMilli() {
			continue
		}
		a.reclaims().enqueue(e.ID)
	}
}

func (a *Angelus) reapsAt(e store.TTLEntry, def time.Duration) int64 {
	if e.Expired(time.Now().UnixMilli()) {
		return e.ReapsAt(def, a.Backend.LastTS(e.ID))
	}
	return e.EmptyReapsAt(a.Backend.LastTS(e.ID))
}

func (a *Angelus) reapOne(id string) error {
	keeper, ok := a.Backend.(ttlKeeper)
	if !ok || a.RemoveAria == nil {
		return nil
	}
	now := time.Now()
	if g, reaped := a.reapedGroupOf(id); reaped {
		if !a.pastGrace(g, now) {
			return nil
		}
		return a.purge(keeper, g)
	}
	return a.expire(keeper, id, now)
}

func (a *Angelus) expire(keeper ttlKeeper, id string, now time.Time) error {
	e, found := keeper.TTLEntryOf(id)
	if !found || !e.Due(now.UnixMilli()) || e.ReapedAtMS > 0 {
		return nil
	}
	if !e.Expired(now.UnixMilli()) {
		return a.expireEmpty(keeper, e, now)
	}
	def := a.keepalive()
	if reaps := e.ReapsAt(def, a.Backend.LastTS(e.ID)); reaps > now.UnixMilli() {
		a.held.release(e.ID)
		slog.Debug("lifetime spent, kept alive by recent access",
			"node", e.ID, "until", time.UnixMilli(reaps))
		return nil
	}
	if _, ready := a.roles(); !ready {
		slog.Debug("lifetime spent, waiting for the role index", "node", e.ID)
		return errNotYet
	}
	taken := keeper.DeleteSet(e.ID)
	if len(taken) == 0 {
		taken = []string{e.ID}
	}
	if _, err := a.topology().Check(sweepingAt(context.Background(), now), hierarchy.System, hierarchy.Plan{Op: hierarchy.Sweep, Node: e.ID, Delete: taken}); err != nil {
		var held *authz.HeldError
		if errors.As(err, &held) {
			a.held.keep(e.ID, held.Node, held.Why, "lifetime spent, kept: "+held.Why, "ttl", e.TTL)
			return nil
		}
		if errors.Is(err, hierarchy.ErrPlanMismatch) || errors.Is(err, store.ErrUnreadMarker) {
			return errNotYet
		}
		return err
	}
	a.held.release(e.ID)
	if err := a.take(keeper, e, taken); err != nil {
		return err
	}
	slog.Info("removed a node whose lifetime was spent",
		"node", e.ID, "ttl", e.TTL, "taken", len(taken),
		"created", time.UnixMilli(e.CreatedAtMS),
		"expired", time.UnixMilli(e.DeadlineMS))
	return nil
}

func (a *Angelus) expireEmpty(keeper ttlKeeper, e store.TTLEntry, now time.Time) error {
	if !a.isEmpty(e.ID) {
		if e.TTL == 0 {
			keeper.TTLForget(e.ID)
		}
		a.held.release(e.ID)
		return nil
	}
	if reaps := e.EmptyReapsAt(a.Backend.LastTS(e.ID)); reaps > now.UnixMilli() {
		a.held.release(e.ID)
		return nil
	}
	if _, ready := a.roles(); !ready {
		return errNotYet
	}
	taken := keeper.DeleteSet(e.ID)
	for _, id := range taken {
		if id != e.ID {
			a.held.keep(e.ID, id, "it would take another node", "empty, kept: it would take another node")
			return nil
		}
	}
	taken = []string{e.ID}
	if _, err := a.topology().Check(sweepingAt(context.Background(), now), hierarchy.System, hierarchy.Plan{Op: hierarchy.Sweep, Node: e.ID, Delete: taken}); err != nil {
		var held *authz.HeldError
		if errors.As(err, &held) {
			a.held.keep(e.ID, held.Node, held.Why, "empty, kept: "+held.Why)
			return nil
		}
		if errors.Is(err, hierarchy.ErrPlanMismatch) || errors.Is(err, store.ErrUnreadMarker) {
			return errNotYet
		}
		return err
	}
	a.held.release(e.ID)
	if err := a.take(keeper, e, taken); err != nil {
		return err
	}
	slog.Info("removed an aria that never had a message", "node", e.ID,
		"created", time.UnixMilli(e.CreatedAtMS))
	return nil
}

const emptyLogCeiling = 64

func (a *Angelus) isEmpty(id string) bool {
	meta, err := a.Backend.Meta(id)
	if err != nil || meta == nil || meta.MessageCount > 0 {
		return false
	}
	log, err := a.Backend.OpenFigIR(id)
	if err != nil || log.Len() > emptyLogCeiling {
		return false
	}
	for _, en := range log.ReadFrom(0, emptyLogCeiling) {
		if !message.IsCeremonial(en.Payload) {
			return false
		}
	}
	return true
}

func (a *Angelus) take(keeper ttlKeeper, e store.TTLEntry, taken []string) error {
	if err := a.scanForRoleIn(taken, e.ID); err != nil {
		return err
	}
	g, capped, err := a.purgeGraceOf(e.ID)
	if err != nil {
		return err
	}
	if g > 0 || !capped {
		var d softDeletion
		_, err := a.topology().Under(sweepingAt(context.Background(), time.Now()), hierarchy.System,
			hierarchy.Plan{Op: hierarchy.Reap, Node: e.ID, Delete: taken},
			func(p hierarchy.Plan) error {
				d = a.submitSoftDelete(e, p.Delete, g)
				return d.failed
			})
		if err != nil {
			_ = d.await()
			return a.notYetIfMoved(err)
		}
		return a.notYetIfMoved(d.await())
	}
	if err := a.removeDecided(e.ID, taken); err != nil {
		return err
	}
	keeper.TTLForget(e.ID)
	return nil
}

func (a *Angelus) otherSandboxIn(taken []string, self string) string {
	own, _ := a.placement(self)
	for _, id := range taken {
		if zone, _ := a.placement(id); zone != own {
			return id
		}
	}
	return ""
}

func (a *Angelus) purgeGraceOf(id string) (grace time.Duration, capped bool, err error) {
	if _, any := a.Settings.ShortestBoxPurgeGrace(); any {
		box, err := a.readSandbox(id)
		if err != nil {
			return 0, false, fmt.Errorf("the box of %s cannot be read, so nobody knows its purge grace: %w", id, err)
		}
		if d, ok := a.Settings.BoxPurgeGrace(box); ok {
			return d, true, nil
		}
	}
	grace, capped = a.Settings.ReapedAgeCap()
	return grace, capped, nil
}

func (a *Angelus) readSandbox(id string) (string, error) {
	snap, err := a.Backend.FormState(id)
	if err != nil {
		return "", err
	}
	if s := snap.Lookup("system.sandbox"); s != nil && *s != "" {
		return *s, nil
	}
	return "local", nil
}

func (a *Angelus) heldIn(taken []string, self string, bound map[string][]int, roles roleSet, def time.Duration, now time.Time) (string, string) {
	if node, why := a.liveIn(taken, bound, roles); why != "" {
		return node, why
	}
	for _, id := range taken {
		meta, _ := a.Backend.Meta(id)
		if a.openInAPager(id) && !meta.PastItsLatest(now.UnixMilli()) {
			return id, "a pane is attending"
		}
		if id == self {
			continue
		}
		var access int64
		if t, ok := a.Backend.(toucher); ok {
			access = t.LastAccess(id)
		} else if meta != nil {
			access = meta.LastAccessMS
		}
		if store.KeptAlive(meta, def, store.LastUse(access, a.Backend.LastTS(id)), now.UnixMilli()) {
			return id, "accessed within its keepalive"
		}
	}
	return "", ""
}

type roleIndexer interface {
	RoleForms() (map[string]string, bool)
}

type roleSet struct {
	forms   map[string]string
	holders map[string]string
}

func newRoleSet(forms map[string]string) roleSet {
	holders := make(map[string]string, len(forms))
	for form, target := range forms {
		if held, ok := holders[target]; !ok || form < held {
			holders[target] = form
		}
	}
	return roleSet{forms: forms, holders: holders}
}

func (r roleSet) isRole(id string) bool {
	_, ok := r.forms[id]
	return ok
}

func (r roleSet) pointingAt(id string) (string, bool) {
	role, ok := r.holders[id]
	return role, ok
}

func (r roleSet) holding(id string) []string {
	var out []string
	for form, target := range r.forms {
		if target == id {
			out = append(out, form)
		}
	}
	return out
}

var errRoleIndexMissed = errors.New("a role the index missed points into the delete set")

var errRoleScanFailed = errors.New("the role scan could not read a form: refusing the delete")

func (a *Angelus) scanForRoleIn(taken []string, root string) error {
	forms, err := a.scanRoleForms()
	if err != nil {
		slog.Error("role scan failed: refusing the delete", "node", root, "err", err)
		return errRoleScanFailed
	}
	scanned := newRoleSet(forms)
	for _, id := range taken {
		if role, ok := scanned.pointingAt(id); ok {
			slog.Error("role index missed a role: refusing the delete",
				"node", root, "target", id, "role", role)
			return errRoleIndexMissed
		}
		if scanned.isRole(id) {
			slog.Error("role index missed a role: refusing the delete", "node", root, "role", id)
			return errRoleIndexMissed
		}
	}
	return nil
}

type roleScanner interface {
	ScanRoleForms() (map[string]string, error)
}

func (a *Angelus) scanRoleForms() (map[string]string, error) {
	if s, ok := a.Backend.(roleScanner); ok {
		return s.ScanRoleForms()
	}
	out := map[string]string{}
	for _, f := range a.Backend.Forms() {
		snap, err := a.Backend.FormState(f.ID)
		if err != nil {
			return nil, fmt.Errorf("role scan: form %s: %w", f.ID, err)
		}
		if v := snap.Lookup("target-aria"); v != nil && *v != "" {
			out[f.ID] = *v
		}
	}
	return out, nil
}

func (a *Angelus) roles() (roleSet, bool) {
	idx, ok := a.Backend.(roleIndexer)
	if !ok {
		return newRoleSet(nil), true
	}
	forms, ready := idx.RoleForms()
	return newRoleSet(forms), ready
}

func (a *Angelus) rolesOrScan() (roleSet, error) {
	roles, ready := a.roles()
	if ready {
		return roles, nil
	}
	forms, err := a.scanRoleForms()
	if err != nil {
		return roleSet{}, err
	}
	return newRoleSet(forms), nil
}

func touches(method string) bool {
	switch method {
	case rpc.MethodQua, rpc.MethodFollow, rpc.MethodBind:
		return true
	}
	return false
}

func (a *Angelus) touch(id string, now time.Time) {
	if t, ok := a.Backend.(toucher); ok {
		t.Touch(id, now)
	}
}

func (a *Angelus) openInAPager(id string) bool {
	if a.Hubs == nil {
		return false
	}
	hb := a.Hubs.get(id)
	return hb != nil && hb.Attached() > 0
}

func (a *Angelus) touchWhatIsOpen(now time.Time) {
	if a.Hubs == nil {
		return
	}
	for _, id := range a.Hubs.ids() {
		if a.openInAPager(id) {
			a.touch(id, now)
		}
	}
}

func (h *handlers) touching(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	if !touches(method) {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		res, err := next(ctx, params)
		if err == nil {
			if id := rpc.AriaOf(params); id != "" && !strings.Contains(id, rpc.NodeSeparator) {
				h.angelus.touch(id, time.Now())
			}
		}
		return res, err
	}
}

func (h *handlers) refuseRetired(method, id string, params json.RawMessage) error {
	if method != rpc.MethodQua || h.angelus.Backend == nil {
		return nil
	}
	meta, _ := h.angelus.Backend.Meta(id)
	if meta == nil || (meta.RetiredAtMS == 0 && meta.ReapedAtMS == 0) {
		return nil
	}
	var req rpc.QuaRequest
	if json.Unmarshal(params, &req) == nil && req.Text == "" && len(req.Images) == 0 && !req.Exact {
		return nil
	}
	if meta.ReapedAtMS > 0 {
		return fmt.Errorf("%w: %s was reaped %s; it takes no prompts (figaro reaped restore %s)",
			ErrReaped, id, time.UnixMilli(meta.ReapedAtMS).Format(time.RFC3339), id)
	}
	why := ""
	if meta.RetiredReason == store.RetiredContext {
		why = " at its context threshold"
	}
	return fmt.Errorf("%w: %s retired%s %s; it takes no prompts (figaro retire --undo %s)",
		ErrRetired, id, why, time.UnixMilli(meta.RetiredAtMS).Format(time.RFC3339), id)
}

func (a *Angelus) purgeDecided(id string, taken []string) error {
	if a.PurgeAriaIf == nil {
		return a.removeDecided(id, taken)
	}
	return a.notYetIfMoved(a.PurgeAriaIf(id, taken))
}

func (a *Angelus) removeDecided(id string, taken []string) error {
	if a.RemoveAriaIf == nil {
		return a.RemoveAria(id, true)
	}
	return a.notYetIfMoved(a.RemoveAriaIf(id, taken))
}

func (a *Angelus) notYetIfMoved(err error) error {
	var held *authz.HeldError
	var busy *hierarchy.BusyError
	switch {
	case errors.As(err, &busy), errors.Is(err, hierarchy.ErrOvertaken):
		slog.Info("delete not taken: another change of the tree goes first", "err", err)
		return errNotYet
	case errors.Is(err, store.ErrIsMoving):
		slog.Info("delete not taken: a node below it is moving", "err", err)
		return errNotYet
	case errors.Is(err, store.ErrDeleteSetChanged), errors.Is(err, hierarchy.ErrPlanMismatch):
		slog.Info("delete not taken: the nodes it would take changed since the decision", "err", err)
		return errNotYet
	case errors.Is(err, store.ErrUnreadMarker):
		return errNotYet
	case errors.As(err, &held):
		slog.Info("delete not taken: a hold appeared since the decision", "node", held.Node, "why", held.Why)
		return errNotYet
	}
	return err
}
