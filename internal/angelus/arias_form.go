package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/recent"
	"github.com/jack-work/figaro/internal/store"
)

const (
	ariasTick      = time.Second
	ariasReconcile = time.Minute
	ariasIdle      = 30 * time.Second
	ariasPair      = 250 * time.Millisecond
)

type callerForm struct {
	form *store.Form
	hub  *ariaHub
}

type ariasWatch struct {
	build       sync.Mutex
	ctx         context.Context
	forms       map[string]callerForm
	used        time.Time
	built       bool
	builtAt     time.Time
	fullAt      time.Time
	recent      recentWant
	global      bool
	globalBuilt bool
	globalShown bool

	seq        uint64
	policy     uint64
	peers      int
	live       map[string]uint64
	rows       map[string]rpc.FigaroInfoResponse
	unlisted   map[string]rpc.FigaroInfoResponse
	globalRows map[string]rpc.FigaroInfoResponse
	layouts    map[string]map[string]*ariasRow
	flat       map[string]map[string]json.RawMessage
}

type recentWant struct {
	asked bool
	built bool
}

func (w *ariasWatch) followed() bool {
	for _, f := range w.forms {
		if f.hub.Attached() > 0 {
			return true
		}
	}
	return false
}

func (w *ariasWatch) builtWithin(d time.Duration) bool {
	w.build.Lock()
	defer w.build.Unlock()
	return w.built && time.Since(w.builtAt) < d
}

func (w *ariasWatch) drop() {
	for _, f := range w.forms {
		f.hub.drop()
	}
}

type ariasForms struct {
	mu      sync.Mutex
	watches map[string]*ariasWatch
	ticking bool
}

var callerFormIDs = []string{rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.TopologyFormID, rpc.RecentFormID}

func isCallerFormID(id string) bool { return slices.Contains(callerFormIDs, id) }

func ariasKey(ctx context.Context) string {
	sub, _ := authz.SubjectOf(ctx)
	groups := slices.Clone(sub.Groups)
	slices.Sort(groups)
	return strings.Join(append([]string{string(authz.DoorOf(ctx)), authz.IssuerOf(ctx), authz.PrincipalText(authz.PrincipalOf(ctx)), sub.Principal.String(), authz.FigaroOf(ctx)}, groups...), "\x00")
}

func (h *handlers) ariasWatchFor(ctx context.Context, id string) (*ariasWatch, bool) {
	key := ariasKey(ctx)
	a := &h.arias
	a.mu.Lock()
	if a.watches == nil {
		a.watches = map[string]*ariasWatch{}
	}
	w, ok := a.watches[key]
	if !ok {
		w = newAriasWatch(context.WithoutCancel(ctx))
		w.recent.asked = id == rpc.RecentFormID
		w.global = id == rpc.GlobalAriasFormID
		a.watches[key] = w
	}
	w.used = time.Now()
	if !a.ticking {
		a.ticking = true
		go h.tickArias()
	}
	a.mu.Unlock()
	if !ok {
		h.rebuildArias(w)
	}
	return w, !ok
}

func newAriasWatch(ctx context.Context) *ariasWatch {
	w := &ariasWatch{ctx: ctx, forms: make(map[string]callerForm, len(callerFormIDs)), layouts: map[string]map[string]*ariasRow{}, flat: map[string]map[string]json.RawMessage{}}
	for _, id := range callerFormIDs {
		w.forms[id] = newCallerForm(id)
	}
	return w
}

func newCallerForm(id string) callerForm {
	f := callerForm{form: store.NewMemForm(), hub: newAriaHub(id)}
	f.form.OnCommit(func(c store.Commit) {
		_ = f.hub.Notify(rpc.MethodFormDelta, rpc.FormDelta{
			Schema: rpc.FormDeltaSchema, AriaID: id, Version: c.Version,
			Patch: c.Patch, At: time.Now().UnixMilli(),
		})
	})
	f.hub.kind = kindFormNode
	f.hub.read = func(_ context.Context, _ string, method string, params json.RawMessage) (any, bool, error) {
		if method != rpc.MethodForm {
			return nil, true, fmt.Errorf("%s is computed for each caller: %s does not apply, read it with %s", id, method, rpc.MethodForm)
		}
		var req rpc.FormRequest
		if len(params) > 0 {
			_ = json.Unmarshal(params, &req)
		}
		if req.Intrinsic != "" && req.Intrinsic != figaro.IntrinsicState {
			return nil, true, fmt.Errorf("%s has no intrinsic %q", id, req.Intrinsic)
		}
		return figaro.FormResponseOf(f.form.Since(req.Since), ""), true, nil
	}
	f.hub.access = func(context.Context, string, json.RawMessage) *rpc.FormAccess {
		return &rpc.FormAccess{Mode: rpc.FormReadOnly}
	}
	f.hub.view = formViewOf
	return f
}

func (h *handlers) tickArias() {
	t := time.NewTicker(ariasTick)
	defer t.Stop()
	for range t.C {
		if !h.ariasTick() {
			return
		}
	}
}

func (h *handlers) ariasTick() bool {
	a := &h.arias
	a.mu.Lock()
	var live []*ariasWatch
	for key, w := range a.watches {
		if !h.ariasMayWatch(w) {
			delete(a.watches, key)
			w.drop()
			continue
		}
		if w.followed() {
			w.used = time.Now()
			live = append(live, w)
			continue
		}
		if time.Since(w.used) > ariasIdle {
			delete(a.watches, key)
		}
	}
	if len(a.watches) == 0 {
		a.ticking = false
		a.mu.Unlock()
		return false
	}
	a.mu.Unlock()
	for _, w := range live {
		h.rebuildArias(w)
	}
	return true
}

func (h *handlers) ariasMayWatch(w *ariasWatch) bool {
	sub, err := authz.SubjectOf(w.ctx)
	if err != nil {
		return false
	}
	if h.angelus.Policies == nil {
		return h.passesUnpoliced(w.ctx, sub)
	}
	return h.angelus.Policies.HoldsRole(sub)
}

type changeJournal interface {
	ChangeSeq() uint64
	ChangedSince(seq uint64) ([]string, uint64)
}

func (h *handlers) rebuildArias(w *ariasWatch) {
	w.build.Lock()
	defer w.build.Unlock()
	w.builtAt = time.Now()
	peers := h.peerCount()
	live := h.liveSignatures()
	policy := h.policyGeneration()
	journal, journaled := h.angelus.Backend.(changeJournal)
	var fresh bool
	var dirty map[string]bool
	switch {
	case !journaled || !w.built || policy != w.policy || time.Since(w.fullAt) >= ariasReconcile:
		var seq uint64
		if journaled {
			seq = journal.ChangeSeq()
		}
		h.listWholly(w)
		clear(w.layouts)
		clear(w.flat)
		w.seq, w.fullAt, fresh = seq, w.builtAt, true
	default:
		ids, seq := journal.ChangedSince(w.seq)
		dirty = liveChanges(w.live, live)
		for _, id := range ids {
			dirty[id] = true
		}
		w.seq = seq
		if len(dirty) > 0 {
			h.relist(w, dirty)
			fresh = true
		}
	}
	fresh = fresh || peers != w.peers
	w.live, w.peers, w.policy, w.built = live, peers, policy, true
	if w.global && !w.globalBuilt {
		h.listGlobal(w)
	}
	if !fresh && (!w.recent.asked || w.recent.built) && (!w.global || w.globalShown) {
		return
	}
	if w.global {
		w.patchArias(rpc.GlobalAriasFormID, sortedRows(w.globalRows), peers, 0, dirty)
		w.globalShown = true
	}
	rows := sortedRows(w.rows)
	shownRows, moreRows := rows, 0
	recentRows, moreRecent := rows, 0
	if authz.DoorOf(w.ctx) == authz.DoorWeb {
		shownRows, moreRows = newestWithAncestors(rows, webWindowRows)
		recentRows, moreRecent = newestRows(rows, webWindowRows)
	}
	if fresh {
		w.patchArias(rpc.AriasFormID, slices.Concat(shownRows, sortedRows(w.unlisted)), peers, moreRows, dirty)
		w.patchKeys(rpc.TopologyFormID, topologyKeys(rows))
	}
	if w.recent.asked && (fresh || !w.recent.built) {
		w.patchKeys(rpc.RecentFormID, recent.Keys(recent.Rows(recentRows), moreRecent))
		w.recent.built = true
	}
}

func (w *ariasWatch) patch(id string, next form.Snapshot) {
	f := w.forms[id].form
	cur, _ := f.Snapshot()
	if patch := next.Diff(cur); !patch.IsIdentity() {
		_, _, _ = f.ApplyEffect(patch, 0)
	}
}

func (h *handlers) listWholly(w *ariasWatch) {
	rows, _ := h.ariasRows(w.ctx)
	w.rows = rowsByID(rows)
	w.unlisted = rowsByID(h.unlistedForms(w.ctx, nil))
	w.globalBuilt = false
}

func (h *handlers) listGlobal(w *ariasWatch) {
	res, err := h.listing(w.ctx, rpc.ListRequest{Global: true}, listScope{unreaped: true})
	if err != nil {
		return
	}
	w.globalRows = rowsByID(res.Figaros)
	w.globalBuilt = true
}

func (h *handlers) relist(w *ariasWatch, dirty map[string]bool) {
	res, err := h.listing(w.ctx, rpc.ListRequest{}, listScope{only: dirty, unreaped: true})
	if err != nil {
		return
	}
	fresh := rowsByID(res.Figaros)
	formsChanged := false
	for id := range dirty {
		if now, ok := fresh[id]; ok {
			w.rows[id] = now
		} else {
			delete(w.rows, id)
		}
		if _, ok := w.unlisted[id]; ok || h.isForm(id) {
			formsChanged = true
		}
	}
	if formsChanged {
		w.unlisted = rowsByID(h.unlistedForms(w.ctx, nil))
	}
	if !w.globalBuilt {
		return
	}
	res, err = h.listing(w.ctx, rpc.ListRequest{Global: true}, listScope{only: dirty, unreaped: true})
	if err != nil {
		w.globalBuilt = false
		return
	}
	global := rowsByID(res.Figaros)
	for id := range dirty {
		if r, ok := global[id]; ok {
			w.globalRows[id] = r
		} else {
			delete(w.globalRows, id)
		}
	}
}

func (h *handlers) isForm(id string) bool {
	n, ok := h.angelus.Backend.NodeLink(id)
	return ok && n.Kind == string(store.KindForm)
}

func (h *handlers) peerCount() int {
	if h.fed == nil {
		return 0
	}
	return len(h.fed.members.Nodes())
}

func (h *handlers) policyGeneration() uint64 {
	if h.angelus.Policies == nil {
		return 0
	}
	return h.angelus.Policies.Generation()
}

func (h *handlers) liveSignatures() map[string]uint64 {
	bound := h.angelus.Registry.BoundPIDsByFigaro()
	out := make(map[string]uint64, len(bound))
	for _, info := range h.angelus.Registry.List() {
		out[info.ID] = signature(fmt.Sprintf("%+v", info))
	}
	for id, pids := range bound {
		slices.Sort(pids)
		out[id] ^= signature(fmt.Sprint(pids))
	}
	return out
}

func signature(s string) uint64 {
	f := fnv.New64a()
	_, _ = f.Write([]byte(s))
	return f.Sum64() | 1
}

func liveChanges(was, now map[string]uint64) map[string]bool {
	dirty := map[string]bool{}
	for id, sig := range now {
		if was[id] != sig {
			dirty[id] = true
		}
	}
	for id := range was {
		if _, ok := now[id]; !ok {
			dirty[id] = true
		}
	}
	return dirty
}

func rowsByID(rows []rpc.FigaroInfoResponse) map[string]rpc.FigaroInfoResponse {
	out := make(map[string]rpc.FigaroInfoResponse, len(rows))
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

func sortedRows(byID map[string]rpc.FigaroInfoResponse) []rpc.FigaroInfoResponse {
	rows := make([]rpc.FigaroInfoResponse, 0, len(byID))
	for _, r := range byID {
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b rpc.FigaroInfoResponse) int { return strings.Compare(a.ID, b.ID) })
	return rows
}

func unreaped(rows []rpc.FigaroInfoResponse) []rpc.FigaroInfoResponse {
	out := rows[:0]
	for _, r := range rows {
		if r.ReapedAt == 0 {
			out = append(out, r)
		}
	}
	return out
}

func (h *handlers) ariasRows(ctx context.Context) ([]rpc.FigaroInfoResponse, int) {
	peers := h.peerCount()
	res, err := h.listing(ctx, rpc.ListRequest{}, listScope{unreaped: true})
	if err != nil {
		return nil, peers
	}
	return res.Figaros, peers
}

type ariasRow struct {
	place      string
	active     int64
	recency    int64
	parented   bool
	keys       map[string]json.RawMessage
	recomputed bool
}

func ariasSnapshot(rows []rpc.FigaroInfoResponse, peers, more int) form.Snapshot {
	return snapshotOf(flatten(ariasLayout(rows, nil, nil), ariasTop(peers, more)))
}

func snapshotOf(keys map[string]json.RawMessage) form.Snapshot {
	return form.Snapshot{}.Apply(form.Build(form.Snapshot{}, keys, nil))
}

func flatten(layout map[string]*ariasRow, top map[string]json.RawMessage) map[string]json.RawMessage {
	keys := maps.Clone(top)
	if keys == nil {
		keys = map[string]json.RawMessage{}
	}
	for _, r := range layout {
		maps.Copy(keys, r.keys)
	}
	return keys
}

func ariasTop(peers, more int) map[string]json.RawMessage {
	top := map[string]json.RawMessage{}
	if peers > 0 {
		top["peers"], _ = json.Marshal(peers)
	}
	if more > 0 {
		top[recent.KeyMore], _ = json.Marshal(more)
	}
	return top
}

func ariasLayout(rows []rpc.FigaroInfoResponse, prev map[string]*ariasRow, dirty map[string]bool) map[string]*ariasRow {
	byID := make(map[string]*rpc.FigaroInfoResponse, len(rows))
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	label := func(r *rpc.FigaroInfoResponse) string {
		if r.Handle != "" {
			return r.Handle
		}
		return r.ID
	}
	var place func(r *rpc.FigaroInfoResponse, seen map[string]bool) string
	place = func(r *rpc.FigaroInfoResponse, seen map[string]bool) string {
		up := drawnUnder(r)
		parent, ok := byID[up]
		if up == "" || !ok || seen[r.ID] {
			return "arias." + label(r)
		}
		seen[r.ID] = true
		return place(parent, seen) + ".forks." + label(r)
	}
	active := make(map[string]int64, len(rows))
	for i := range rows {
		r := &rows[i]
		active[r.ID] = r.LastActive
		if holder, ok := byID[r.TargetAria]; ok && r.Kind == string(store.KindForm) {
			active[r.ID] = max(r.LastActive, holder.LastActive)
		}
	}
	recency := make(map[string]int64, len(rows))
	for i := range rows {
		r := &rows[i]
		seen := map[string]bool{}
		for at := r; at != nil && !seen[at.ID]; at = byID[drawnUnder(at)] {
			seen[at.ID] = true
			recency[at.ID] = max(recency[at.ID], active[r.ID])
		}
	}
	out := make(map[string]*ariasRow, len(rows))
	for i := range rows {
		r := &rows[i]
		_, parented := byID[r.Parent]
		next := &ariasRow{place: place(r, map[string]bool{}), active: active[r.ID], recency: recency[r.ID], parented: parented}
		if p, ok := prev[r.ID]; ok && !dirty[r.ID] && p.place == next.place && p.active == next.active && p.recency == next.recency && p.parented == next.parented {
			next.keys = p.keys
		} else {
			next.keys, next.recomputed = ariasRowKeys(r, next), true
		}
		out[r.ID] = next
	}
	return out
}

func ariasRowKeys(r *rpc.FigaroInfoResponse, at *ariasRow) map[string]json.RawMessage {
	keys := map[string]json.RawMessage{}
	base := at.place + "."
	put := func(k string, v any) {
		raw, _ := json.Marshal(v)
		keys[base+k] = raw
	}
	put("id", r.ID)
	put("state", r.State)
	if at.parented {
		put("parent", r.Parent)
	}
	if r.Mantra != "" {
		put("mantra", r.Mantra)
	}
	if r.ContextTokens > 0 {
		put("ctx", r.ContextTokens)
	}
	if r.ContextLimit > 0 {
		put("ctx_limit", r.ContextLimit)
	}
	if at.active > 0 {
		put("active_at", at.active)
	}
	if at.recency > 0 {
		put("recency", at.recency)
	}
	if r.RetiredAt > 0 {
		put("retired_at", r.RetiredAt)
	}
	if r.Cwd != "" {
		put("cwd", r.Cwd)
	}
	if len(r.Roles) > 0 {
		put("role", rpc.JoinRoleAddresses(r.Roles))
	}
	if r.Kind == string(store.KindForm) {
		put("kind", r.Kind)
		if r.Name != "" {
			put("name", r.Name)
		}
		if r.TargetAria != "" {
			put("target", r.TargetAria)
		}
	}
	if at := rowReapsAt(r); at > 0 {
		put("reaps_at", at)
	}
	if len(r.BoundPIDs) > 0 {
		put("bound", true)
	}
	return keys
}

func (w *ariasWatch) patchArias(id string, rows []rpc.FigaroInfoResponse, peers, more int, dirty map[string]bool) {
	prev := w.layouts[id]
	next := ariasLayout(rows, prev, dirty)
	top := ariasTop(peers, more)
	w.layouts[id] = next
	set := map[string]json.RawMessage{}
	whole := prev == nil
	for k, v := range top {
		if !bytes.Equal(w.flat[id][k], v) {
			set[k] = v
		}
	}
	for k := range w.flat[id] {
		if _, ok := top[k]; !ok {
			whole = true
		}
	}
	w.flat[id] = top
	for rid, r := range next {
		if !r.recomputed {
			continue
		}
		var old map[string]json.RawMessage
		if p := prev[rid]; p != nil {
			old = p.keys
		}
		for k, v := range r.keys {
			if !bytes.Equal(old[k], v) {
				set[k] = v
			}
		}
		for k := range old {
			if _, ok := r.keys[k]; !ok {
				whole = true
			}
		}
	}
	for rid := range prev {
		if _, ok := next[rid]; !ok {
			whole = true
		}
	}
	if whole {
		w.patch(id, snapshotOf(flatten(next, top)))
		return
	}
	w.set(id, set)
}

func (w *ariasWatch) patchKeys(id string, keys map[string]json.RawMessage) {
	prev, seen := w.flat[id]
	w.flat[id] = keys
	if !seen {
		w.patch(id, snapshotOf(keys))
		return
	}
	set := map[string]json.RawMessage{}
	for k, v := range keys {
		if !bytes.Equal(prev[k], v) {
			set[k] = v
		}
	}
	for k := range prev {
		if _, ok := keys[k]; !ok {
			w.patch(id, snapshotOf(keys))
			return
		}
	}
	w.set(id, set)
}

func (w *ariasWatch) set(id string, keys map[string]json.RawMessage) {
	if len(keys) == 0 {
		return
	}
	f := w.forms[id].form
	cur, _ := f.Snapshot()
	if patch := form.Build(cur, keys, nil); !patch.IsIdentity() {
		_, _, _ = f.ApplyEffect(patch, 0)
	}
}

func (h *handlers) callerFormMethod(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	w, built := h.ariasWatchFor(ctx, id)
	if id == rpc.GlobalAriasFormID && !built {
		w.build.Lock()
		w.global = true
		w.build.Unlock()
	}
	if id == rpc.RecentFormID && !built {
		w.askRecent()
	}
	hb := w.forms[id].hub
	switch method {
	case rpc.MethodFollow:
		ch, err := followChannels(params)
		if err != nil {
			return nil, err
		}
		if f := followerOf(ctx); f != nil {
			f.follow(hb, ch)
		}
		return rpc.FollowResponse{OK: true, FigaroID: id}, nil
	case rpc.MethodForm:
		if !built && (id != rpc.TopologyFormID || !w.builtWithin(ariasPair)) {
			h.rebuildArias(w)
		}
		return hb.route(ctx, method, params)
	case rpc.MethodSet:
		if id == rpc.TopologyFormID {
			h.rebuildArias(w)
			res, err := h.arrange(ctx, w.forms[id].form, params)
			if err != nil {
				return nil, err
			}
			if res.Outcome == rpc.OutcomeApplied {
				h.rebuildArias(w)
				res.Version = w.forms[id].form.Read().Version
			}
			return res, nil
		}
	}
	return nil, fmt.Errorf("%s is computed for each caller and read-only: %s does not apply", id, method)
}

func rowReapsAt(r *rpc.FigaroInfoResponse) int64 {
	if r.ReapsAt > 0 {
		return r.ReapsAt
	}
	return r.ExpiresAt
}

func drawnUnder(r *rpc.FigaroInfoResponse) string {
	if r.Present != "" {
		return r.Present
	}
	return r.Parent
}
