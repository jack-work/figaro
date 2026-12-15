package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/mark"
	"github.com/jack-work/figaro/internal/recent"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
)

const (
	ariasTick      = time.Second
	ariasReconcile = time.Minute
	ariasIdle      = 10 * time.Minute
	ariasToolIdle  = 30 * time.Second
	ariasPair      = 250 * time.Millisecond
)

type callerForm struct {
	form *store.Form
	hub  *ariaHub
}

type incarnation struct{ atomic.Uint64 }

func newIncarnation() *incarnation {
	i := &incarnation{}
	i.Store(figaro.NextIncarnation())
	return i
}

type ariasShared struct {
	moving      sync.Mutex
	mu          sync.Mutex
	built       bool
	fullAt      time.Time
	seq         uint64
	policy      uint64
	peers       int
	live        map[string]uint64
	rows        map[string]rpc.FigaroInfoResponse
	forms       map[string]rpc.FigaroInfoResponse
	global      map[string]rpc.FigaroInfoResponse
	globalBuilt bool
	version     uint64
	whole       uint64
	formsAt     uint64
	globalWhole uint64
	changed     map[string]uint64
	view        *ariasView
}

type ariasReader struct {
	sub     jkauthz.Subject
	known   bool
	policed bool
	passes  bool
	view    authz.FigaroView
}

func (r ariasReader) readable(rows []rpc.FigaroInfoResponse) ([]rpc.FigaroInfoResponse, unreadableRows, map[string]bool) {
	switch {
	case !r.known:
		return nil, unreadableRows{}, nil
	case !r.policed && r.passes:
		return rows, unreadableRows{}, nil
	case !r.policed:
		return nil, unreadableRows{}, nil
	}
	return readableIn(r.view, r.sub, rows)
}

type ariasView struct {
	build       sync.Mutex
	ctx         context.Context
	reader      ariasReader
	forms       map[string]callerForm
	incarnation *incarnation
	built       bool
	builtAt     time.Time
	fullAt      time.Time
	recent      recentWant
	global      bool
	globalShown bool

	at         uint64
	policy     uint64
	globalAt   uint64
	rows       map[string]rpc.FigaroInfoResponse
	unlisted   map[string]rpc.FigaroInfoResponse
	globalRows map[string]rpc.FigaroInfoResponse
	layouts    map[string]map[string]*ariasRow
	flat       map[string]map[string]json.RawMessage
}

func newAriasView(ctx context.Context, reader ariasReader) *ariasView {
	v := &ariasView{ctx: ctx, reader: reader, forms: make(map[string]callerForm, len(callerFormIDs)), incarnation: newIncarnation(), layouts: map[string]map[string]*ariasRow{}, flat: map[string]map[string]json.RawMessage{}}
	for _, id := range callerFormIDs {
		v.forms[id] = newCallerForm(id, v.incarnation)
	}
	return v
}

type recentWant struct {
	asked bool
	built bool
}

func (v *ariasView) builtWithin(d time.Duration) bool {
	v.build.Lock()
	defer v.build.Unlock()
	return v.built && time.Since(v.builtAt) < d
}

func (v *ariasView) wantsGlobal() bool {
	v.build.Lock()
	defer v.build.Unlock()
	return v.global
}

func (v *ariasView) askGlobal() {
	v.build.Lock()
	v.global = true
	v.build.Unlock()
}

func (v *ariasView) askRecent() {
	v.build.Lock()
	v.recent.asked = true
	v.build.Unlock()
}

func (v *ariasView) holds(f *follower) bool {
	for _, cf := range v.forms {
		if cf.hub.holds(f) {
			return true
		}
	}
	return false
}

type ariasWatch struct {
	key         string
	ctx         context.Context
	reader      ariasReader
	idle        time.Duration
	generation  uint64
	fingerprint string
	shareable   bool
	members     sync.Map
	used        time.Time

	mu          sync.Mutex
	view        *ariasView
	shared      bool
	seen        uint64
	globalSeen  bool
	wantsGlobal bool
	wantsRecent bool
	checked     int
}

func (w *ariasWatch) current() *ariasView {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.view
}

func (w *ariasWatch) isShared() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.shared
}

func (w *ariasWatch) followed(shared *ariasView) bool {
	v := w.current()
	if v == nil {
		return false
	}
	held := false
	w.members.Range(func(k, _ any) bool {
		f := k.(*follower)
		switch {
		case f.isClosed():
			w.members.Delete(f)
		case v.holds(f):
			held = true
		case v != shared && shared.holds(f):
			w.evict(shared, f)
		default:
			w.members.Delete(f)
		}
		return true
	})
	return held
}

func (w *ariasWatch) builtWithin(d time.Duration) bool {
	v := w.current()
	return v != nil && v.builtWithin(d)
}

func (w *ariasWatch) followers() []*follower {
	var out []*follower
	w.members.Range(func(k, _ any) bool {
		out = append(out, k.(*follower))
		return true
	})
	return out
}

func (w *ariasWatch) drop() {
	v, shared := w.current(), w.isShared()
	if v == nil {
		return
	}
	if !shared {
		for _, f := range v.forms {
			f.hub.drop()
		}
		return
	}
	for _, f := range w.followers() {
		for _, cf := range v.forms {
			cf.hub.release(f)
		}
		w.members.Delete(f)
	}
}

func (w *ariasWatch) close() {
	v, shared := w.current(), w.isShared()
	if v == nil {
		return
	}
	if !shared {
		for _, f := range v.forms {
			f.hub.Close()
		}
		return
	}
	for _, f := range w.followers() {
		w.evict(v, f)
	}
}

func (w *ariasWatch) evict(v *ariasView, f *follower) {
	w.members.Delete(f)
	for _, cf := range v.forms {
		cf.hub.evict(f)
	}
}

func (w *ariasWatch) join(f *follower, figaro string) {
	w.members.Store(f, figaro)
}

func (h *handlers) evictChangedMembers(w *ariasWatch) {
	p := h.angelus.Policies
	v := w.current()
	if p == nil || v == nil {
		return
	}
	w.members.Range(func(k, val any) bool {
		f, figaro := k.(*follower), val.(string)
		if f.isClosed() {
			w.members.Delete(f)
			return true
		}
		if figaro == "" || p.Figaro(figaro).ReadKey() == w.fingerprint {
			return true
		}
		w.evict(v, f)
		return true
	})
}

type ariasForms struct {
	mu      sync.Mutex
	watches map[string]*ariasWatch
	ticking bool
}

var callerFormIDs = []string{rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.TopologyFormID, rpc.RecentFormID}

func isCallerFormID(id string) bool { return slices.Contains(callerFormIDs, id) }

type ariasIdentity struct {
	tool        bool
	key         string
	reader      ariasReader
	fingerprint string
	generation  uint64
}

func (h *handlers) ariasKey(ctx context.Context) string { return h.ariasIdentityOf(ctx).key }

func (h *handlers) ariasIdentityOf(ctx context.Context) ariasIdentity {
	sub, err := authz.SubjectOf(ctx)
	id := ariasIdentity{reader: ariasReader{sub: sub, known: err == nil}, fingerprint: authz.FigaroOf(ctx)}
	id.tool = id.fingerprint != ""
	groups := slices.Clone(sub.Groups)
	slices.Sort(groups)
	if p := h.angelus.Policies; p != nil {
		id.generation = p.Generation()
		id.reader.policed, id.reader.view = true, p.Figaro(id.fingerprint)
		id.fingerprint = id.reader.view.ReadKey()
	} else if id.reader.known {
		id.reader.passes = h.passesUnpoliced(ctx, sub)
	}
	id.key = strings.Join(append([]string{string(authz.EndpointOf(ctx)), authz.IssuerOf(ctx), authz.PrincipalText(authz.PrincipalOf(ctx)), sub.Principal.String(), strconv.FormatUint(id.generation, 10), id.fingerprint}, groups...), "\x00")
	return id
}

func (h *handlers) newAriasWatch(ctx context.Context) *ariasWatch {
	return newAriasWatchAs(ctx, h.ariasIdentityOf(ctx))
}

func (h *handlers) ariasWatchFor(ctx context.Context, id string) (*ariasWatch, bool) {
	who := h.ariasIdentityOf(ctx)
	key := who.key
	a := &h.arias
	a.mu.Lock()
	if a.watches == nil {
		a.watches = map[string]*ariasWatch{}
	}
	w, ok := a.watches[key]
	if !ok {
		w = newAriasWatchAs(context.WithoutCancel(ctx), who)
		a.watches[key] = w
	}
	w.used = time.Now()
	w.want(id)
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

func (w *ariasWatch) want(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch id {
	case rpc.GlobalAriasFormID:
		w.wantsGlobal = true
	case rpc.RecentFormID:
		w.wantsRecent = true
	}
}

func newAriasWatchAs(ctx context.Context, who ariasIdentity) *ariasWatch {
	idle := ariasIdle
	if who.tool {
		idle = ariasToolIdle
	}
	return &ariasWatch{key: who.key, ctx: ctx, idle: idle, reader: who.reader, fingerprint: who.fingerprint, generation: who.generation, shareable: authz.EndpointOf(ctx) != authz.EndpointWeb}
}

func newCallerForm(id string, inc *incarnation) callerForm {
	f := callerForm{form: store.NewMemForm(), hub: newAriaHub(id)}
	f.form.OnCommit(func(c store.Commit) {
		_ = f.hub.Notify(rpc.MethodFormDelta, rpc.FormDelta{
			Schema: rpc.FormDeltaSchema, AriaID: id, Incarnation: inc.Load(), Version: c.Version,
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
		since := req.Since
		if req.Incarnation != inc.Load() {
			since = 0
		}
		resp := figaro.FormResponseOf(f.form.Since(since), "")
		resp.Incarnation = inc.Load()
		return resp, true, nil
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
	global := false
	generation := h.policyGeneration()
	shared := h.sharedView()
	for key, w := range a.watches {
		if !h.ariasMayWatch(w) {
			delete(a.watches, key)
			w.drop()
			continue
		}
		if w.generation != generation {
			delete(a.watches, key)
			w.close()
			continue
		}
		if w.followed(shared) {
			w.used = time.Now()
			live = append(live, w)
			global = global || w.wantsGlobalForms()
			continue
		}
		if time.Since(w.used) > w.idleFor() {
			delete(a.watches, key)
		}
	}
	if len(a.watches) == 0 {
		a.ticking = false
		a.mu.Unlock()
		return false
	}
	a.mu.Unlock()
	if len(live) == 0 {
		return true
	}
	pre := h.prelistIfDue()
	h.ariasShared.moving.Lock()
	defer h.ariasShared.moving.Unlock()
	held := mark.Span("arias.tick", "live", len(live))
	changed := h.refreshSharedFrom(global, pre)
	refreshed := mark.Span("arias.tick.place")
	sharedLive := false
	for _, w := range live {
		h.evictChangedMembers(w)
		if w.isShared() {
			sharedLive = true
			continue
		}
		h.placeArias(w)
		h.deriveArias(w.current())
	}
	refreshed()
	if sharedLive {
		derived := mark.Span("arias.tick.shared")
		h.placeSharedBut(nil)
		h.deriveArias(shared)
		derived()
	}
	held("changed", changed)
	return true
}

func (w *ariasWatch) idleFor() time.Duration {
	if w.isShared() {
		return ariasIdle
	}
	return w.idle
}

func (w *ariasWatch) wantsGlobalForms() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wantsGlobal
}

func (h *handlers) ariasMayWatch(w *ariasWatch) bool {
	if !w.reader.known {
		return false
	}
	if h.angelus.Policies == nil {
		return w.reader.passes
	}
	return h.angelus.Policies.HoldsRole(w.reader.sub)
}

type changeJournal interface {
	ChangeSeq() uint64
	ChangedSince(seq uint64) ([]string, uint64)
}

type prelisted struct {
	policy uint64
	seq    uint64
	live   map[string]uint64
	rows   map[string]rpc.FigaroInfoResponse
	forms  map[string]rpc.FigaroInfoResponse
}

func (h *handlers) prelistIfDue() *prelisted {
	s := &h.ariasShared
	s.mu.Lock()
	due := s.built && time.Since(s.fullAt) >= ariasReconcile
	s.mu.Unlock()
	journal, journaled := h.angelus.Backend.(changeJournal)
	if !due || !journaled {
		return nil
	}
	p := &prelisted{policy: h.policyGeneration(), seq: journal.ChangeSeq(), live: h.liveSignatures()}
	p.rows = rowsByID(h.sharedListing(rpc.ListRequest{}, nil))
	p.forms = rowsByID(h.formRows())
	return p
}

func (h *handlers) refreshShared(global bool) bool { return h.refreshSharedFrom(global, nil) }

func (h *handlers) refreshSharedFrom(global bool, pre *prelisted) bool {
	s := &h.ariasShared
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.version
	peers := h.peerCount()
	live := h.liveSignatures()
	policy := h.policyGeneration()
	journal, journaled := h.angelus.Backend.(changeJournal)
	reconcile := 2 * ariasReconcile
	if pre != nil {
		reconcile = ariasReconcile
	}
	switch {
	case !journaled || !s.built || policy != s.policy || time.Since(s.fullAt) >= reconcile:
		var seq uint64
		if journaled {
			seq = journal.ChangeSeq()
		}
		s.version++
		swapped := pre != nil && journaled && pre.policy == policy && s.built && policy == s.policy
		if swapped {
			s.rows, s.forms, seq = pre.rows, pre.forms, pre.seq
		} else {
			s.rows = rowsByID(h.sharedListing(rpc.ListRequest{}, nil))
			s.forms = rowsByID(h.formRows())
		}
		s.global, s.globalBuilt = nil, false
		s.changed = map[string]uint64{}
		s.whole, s.formsAt = s.version, s.version
		s.seq, s.fullAt = seq, time.Now()
		if swapped {
			h.replayShared(journal, pre.live, live)
		}
	default:
		h.replayShared(journal, s.live, live)
	}
	if s.built && peers != s.peers {
		s.version++
	}
	s.live, s.peers, s.policy, s.built = live, peers, policy, true
	if global && !s.globalBuilt {
		s.version++
		s.global = rowsByID(h.sharedListing(rpc.ListRequest{Global: true}, nil))
		s.globalBuilt, s.globalWhole = true, s.version
	}
	return s.version != was
}

func (h *handlers) replayShared(journal changeJournal, was, now map[string]uint64) {
	s := &h.ariasShared
	ids, seq := journal.ChangedSince(s.seq)
	dirty := liveChanges(was, now)
	for _, id := range ids {
		dirty[id] = true
	}
	s.seq = seq
	if len(dirty) > 0 {
		h.relistShared(dirty)
	}
}

func (h *handlers) sharedListing(req rpc.ListRequest, only map[string]bool) []rpc.FigaroInfoResponse {
	res, err := h.listing(context.Background(), req, listScope{only: only, unreaped: true, unchecked: true})
	if err != nil {
		return nil
	}
	return res.Figaros
}

func (h *handlers) relistShared(dirty map[string]bool) {
	s := &h.ariasShared
	s.version++
	fresh := rowsByID(h.sharedListing(rpc.ListRequest{}, dirty))
	formsChanged := false
	for id := range dirty {
		if now, ok := fresh[id]; ok {
			s.rows[id] = now
		} else {
			delete(s.rows, id)
		}
		s.changed[id] = s.version
		if _, ok := s.forms[id]; ok || h.isForm(id) {
			formsChanged = true
		}
	}
	if formsChanged {
		s.forms = rowsByID(h.formRows())
		s.formsAt = s.version
	}
	if !s.globalBuilt {
		return
	}
	global := rowsByID(h.sharedListing(rpc.ListRequest{Global: true}, dirty))
	for id := range dirty {
		if r, ok := global[id]; ok {
			s.global[id] = r
		} else {
			delete(s.global, id)
		}
	}
}

func visible(r ariasReader, rows map[string]rpc.FigaroInfoResponse, only map[string]bool) map[string]rpc.FigaroInfoResponse {
	pick := make([]rpc.FigaroInfoResponse, 0, len(rows))
	for id, r := range rows {
		if only == nil || only[id] {
			pick = append(pick, r)
		}
	}
	kept, _, listedOnly := r.readable(pick)
	out := make(map[string]rpc.FigaroInfoResponse, len(kept))
	for _, r := range kept {
		if listedOnly[r.ID] {
			r = r.ListingRow()
		}
		out[r.ID] = r
	}
	return out
}

func visibleForms(r ariasReader, forms map[string]rpc.FigaroInfoResponse) map[string]rpc.FigaroInfoResponse {
	kept, _, _ := r.readable(sortedRows(forms))
	return rowsByID(kept)
}

func revisit(r ariasReader, into, from map[string]rpc.FigaroInfoResponse, dirty map[string]bool) {
	seen := visible(r, from, dirty)
	for id := range dirty {
		if r, ok := seen[id]; ok {
			into[id] = r
		} else {
			delete(into, id)
		}
	}
}

func (h *handlers) rebuildArias(w *ariasWatch) {
	s := &h.ariasShared
	waited := mark.Span("arias.wait", "for", "rebuild")
	s.moving.Lock()
	waited()
	defer s.moving.Unlock()
	h.rebuildAriasLocked(w)
}

func (h *handlers) rebuildAriasLocked(w *ariasWatch) {
	h.evictChangedMembers(w)
	h.refreshShared(w.wantsGlobalForms())
	h.placeArias(w)
	if w.isShared() {
		h.placeSharedBut(w)
	}
	h.deriveArias(w.current())
}

func (h *handlers) followArias(w *ariasWatch, f *follower, ch channels, id, figaro string) bool {
	waited := mark.Span("arias.wait", "for", "follow")
	h.ariasShared.moving.Lock()
	defer h.ariasShared.moving.Unlock()
	waited()
	h.rebuildAriasLocked(w)
	a := &h.arias
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.watches[w.key] != w || w.generation != h.policyGeneration() {
		return false
	}
	if f.follow(w.current().forms[id].hub, ch) {
		w.join(f, figaro)
	}
	return true
}

func (h *handlers) placeSharedBut(w *ariasWatch) {
	a := &h.arias
	a.mu.Lock()
	others := make([]*ariasWatch, 0, len(a.watches))
	for _, o := range a.watches {
		if o != w {
			others = append(others, o)
		}
	}
	a.mu.Unlock()
	for _, o := range others {
		if o.isShared() {
			h.evictChangedMembers(o)
			h.placeArias(o)
		}
	}
}

var allRows = ariasReader{known: true, passes: true}

func (h *handlers) sharedView() *ariasView {
	s := &h.ariasShared
	s.mu.Lock()
	defer s.mu.Unlock()
	return h.sharedViewLocked()
}

func (h *handlers) sharedViewLocked() *ariasView {
	s := &h.ariasShared
	if s.view == nil {
		s.view = newAriasView(context.Background(), allRows)
	}
	return s.view
}

func (h *handlers) placeArias(w *ariasWatch) {
	s := &h.ariasShared
	s.mu.Lock()
	shared := h.sharedViewLocked()
	w.mu.Lock()
	var left *ariasView
	switch {
	case w.view == nil:
		if w.shareable && w.readsEveryLocked(s, true) {
			w.view, w.shared = shared, true
		} else {
			w.view = newAriasView(w.ctx, w.reader)
		}
	case w.shared && !w.readsEveryLocked(s, s.whole > w.seen):
		left, w.view, w.shared = w.view, newAriasView(w.ctx, w.reader), false
	}
	if w.shared {
		w.seen = s.version
		w.globalSeen = w.globalSeen || s.globalBuilt
	}
	v, global, recent := w.view, w.wantsGlobal, w.wantsRecent
	w.mu.Unlock()
	s.mu.Unlock()
	if global {
		v.askGlobal()
	}
	if recent {
		v.askRecent()
	}
	if left == nil && v != shared {
		left = shared
	}
	if left == nil {
		return
	}
	for _, f := range w.followers() {
		if left.holds(f) {
			w.evict(left, f)
		}
	}
}

func (w *ariasWatch) readsEveryLocked(s *ariasShared, full bool) bool {
	pick := func(rows map[string]rpc.FigaroInfoResponse, all bool) []rpc.FigaroInfoResponse {
		out := make([]rpc.FigaroInfoResponse, 0, len(rows))
		for id, r := range rows {
			if all || s.changed[id] > w.seen {
				out = append(out, r)
			}
		}
		return out
	}
	check := slices.Concat(pick(s.rows, full), pick(s.forms, full || s.formsAt > w.seen))
	if s.globalBuilt {
		check = append(check, pick(s.global, full || !w.globalSeen)...)
	}
	n := len(check)
	w.checked = n
	kept, _, listedOnly := w.reader.readable(check)
	return len(kept) == n && len(listedOnly) == 0
}

func (h *handlers) deriveArias(w *ariasView) {
	w.build.Lock()
	defer w.build.Unlock()
	w.builtAt = time.Now()
	s := &h.ariasShared
	s.mu.Lock()
	var dirty map[string]bool
	fresh, globalFresh := false, false
	switch {
	case !w.built || s.whole > w.at || s.policy != w.policy || time.Since(w.fullAt) >= ariasReconcile:
		w.rows = visible(w.reader, s.rows, nil)
		w.unlisted = visibleForms(w.reader, s.forms)
		w.globalRows, w.globalAt = nil, 0
		if w.built && s.policy != w.policy {
			w.incarnation.Store(figaro.NextIncarnation())
		}
		clear(w.layouts)
		clear(w.flat)
		w.fullAt, fresh = w.builtAt, true
	case s.version != w.at:
		dirty = map[string]bool{}
		for id, at := range s.changed {
			if at > w.at {
				dirty[id] = true
			}
		}
		revisit(w.reader, w.rows, s.rows, dirty)
		if s.formsAt > w.at {
			w.unlisted = visibleForms(w.reader, s.forms)
		}
		if w.globalRows != nil && len(dirty) > 0 {
			revisit(w.reader, w.globalRows, s.global, dirty)
			globalFresh = true
		}
		fresh = true
	}
	if w.global && s.globalBuilt && w.globalAt < s.globalWhole {
		w.globalRows, w.globalAt = visible(w.reader, s.global, nil), s.globalWhole
		globalFresh = true
	}
	w.at, w.policy, w.built = s.version, s.policy, true
	peers := s.peers
	s.mu.Unlock()
	if !fresh && !globalFresh && (!w.recent.asked || w.recent.built) && (!w.global || w.globalShown) {
		return
	}
	if w.global && (fresh || globalFresh || !w.globalShown) {
		w.patchArias(rpc.GlobalAriasFormID, sortedRows(w.globalRows), peers, 0, dirty)
		w.globalShown = true
	}
	rows := sortedRows(w.rows)
	shownRows, moreRows := rows, 0
	recentRows, moreRecent := rows, 0
	if authz.EndpointOf(w.ctx) == authz.EndpointWeb {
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

func (w *ariasView) patch(id string, next form.Snapshot) {
	f := w.forms[id].form
	cur, _ := f.Snapshot()
	if patch := next.Diff(cur); !patch.IsIdentity() {
		_, _, _ = f.ApplyEffect(patch, 0)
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

func (w *ariasView) patchArias(id string, rows []rpc.FigaroInfoResponse, peers, more int, dirty map[string]bool) {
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

func (w *ariasView) patchKeys(id string, keys map[string]json.RawMessage) {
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

func (w *ariasView) set(id string, keys map[string]json.RawMessage) {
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
	var done func(...any)
	if method == rpc.MethodForm {
		done = mark.Span("arias.read", "form", id)
	}
	w, built := h.ariasWatchFor(ctx, id)
	switch method {
	case rpc.MethodFollow:
		ch, err := followChannels(params)
		if err != nil {
			return nil, err
		}
		if f := followerOf(ctx); f != nil {
			for !h.followArias(w, f, ch, id, authz.FigaroOf(ctx)) {
				w, _ = h.ariasWatchFor(ctx, id)
			}
		}
		return rpc.FollowResponse{OK: true, FigaroID: id}, nil
	case rpc.MethodForm:
		if !built && (id != rpc.TopologyFormID || !w.builtWithin(ariasPair)) {
			h.rebuildArias(w)
		}
		out, err := w.current().forms[id].hub.route(ctx, method, params)
		resp, _ := out.(rpc.FormResponse)
		w.mu.Lock()
		checked := w.checked
		w.mu.Unlock()
		done("new", built, "shared", w.isShared(), "checked", checked, "delta", resp.Delta, "version", resp.Version)
		return out, err
	case rpc.MethodSet:
		if id == rpc.TopologyFormID {
			h.rebuildArias(w)
			res, err := h.arrange(ctx, w.current().forms[id].form, params)
			if err != nil {
				return nil, err
			}
			if res.Outcome == rpc.OutcomeApplied {
				h.rebuildArias(w)
				res.Version = w.current().forms[id].form.Read().Version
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
