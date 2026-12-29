package angelus

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

type listEnrichment struct {
	index  int
	ariaID string
}

func (h *handlers) list(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ListRequest
	_ = json.Unmarshal(params, &req)
	return h.listing(ctx, req, listScope{})
}

type listScope struct {
	only      map[string]bool
	unreaped  bool
	unchecked bool
}

type unreapedLister interface {
	UnreapedConversations() []store.NodeView
	IsReaped(id string) bool
}

func (h *handlers) listing(ctx context.Context, req rpc.ListRequest, scope listScope) (rpc.ListResponse, error) {
	only := scope.only
	reaps, _ := h.angelus.Backend.(unreapedLister)
	live := h.angelus.Registry.List()
	boundPIDs := h.angelus.Registry.BoundPIDsByFigaro()
	result := make([]rpc.FigaroInfoResponse, 0, len(live))
	enrichments := make([]listEnrichment, 0, len(live))
	seen := make(map[string]struct{}, len(live))
	for _, info := range live {
		if only != nil && !only[info.ID] {
			continue
		}
		seen[info.ID] = struct{}{}
		entry := rpc.FigaroInfoResponse{
			ID:               info.ID,
			State:            info.State,
			Provider:         info.Provider,
			Model:            info.Model,
			MessageCount:     info.MessageCount,
			TokensIn:         info.TokensIn,
			TokensOut:        info.TokensOut,
			CacheReadTokens:  info.CacheReadTokens,
			CacheWriteTokens: info.CacheWriteTokens,
			ContextTokens:    info.ContextTokens,
			ContextLimit:     info.ContextLimit,
			ContextExact:     info.ContextExact,
			CreatedAt:        info.CreatedAt.UnixMilli(),
			LastActive:       info.LastActive.UnixMilli(),
			AgentSince:       info.AgentSince.UnixMilli(),
			WokeBy:           info.WokeBy,
			Mantra:           info.Mantra,
			Cwd:              info.Cwd,
			BoundPIDs:        boundPIDs[info.ID],
		}
		if h.angelus.Backend != nil {
			if meta, _ := h.angelus.Backend.Meta(info.ID); meta != nil {
				entry.RetiredAt, entry.RetiredReason = meta.RetiredAtMS, meta.RetiredReason
				entry.ReapedAt = meta.ReapedAtMS
				entry.Kind, entry.TurnCount = meta.Kind, meta.TurnCount
				entry.Unreaped = unreapedOf(meta)
			}
			h.fillFanout(&entry)
		}
		if scope.unreaped && entry.ReapedAt > 0 {
			continue
		}
		result = append(result, entry)
	}

	var nodeList []store.NodeView
	nodeByID := map[string]store.NodeView{}
	var conversationIDs []string
	if h.angelus.Backend != nil {
		switch {
		case only != nil:
			nodeList = h.nodesOnly(only, req.Global)
			if scope.unreaped && reaps != nil {
				nodeList = slices.DeleteFunc(nodeList, func(n store.NodeView) bool { return reaps.IsReaped(n.ID) })
			}
		case req.IDsOnly && !req.Global:
			conversationIDs = h.angelus.Backend.ConversationIDs()
			for _, f := range h.angelus.Backend.Forms() {
				conversationIDs = append(conversationIDs, f.ID)
			}
		case req.Global:
			nodeList = h.angelus.Backend.Nodes()
			if scope.unreaped && reaps != nil {
				nodeList = slices.DeleteFunc(nodeList, func(n store.NodeView) bool { return n.Kind == conversationKind && reaps.IsReaped(n.ID) })
			}
		case scope.unreaped && reaps != nil:
			nodeList = reaps.UnreapedConversations()
		default:
			nodeList = h.angelus.Backend.Conversations()
		}
		nodeByID = make(map[string]store.NodeView, len(nodeList))
		for _, n := range nodeList {
			if n.Kind == conversationKind {
				conversationIDs = append(conversationIDs, n.ID)
			}
			if !req.IDsOnly {
				nodeByID[n.ID] = n
			}
		}
	}

	result = slices.Grow(result, len(conversationIDs))
	enrichments = slices.Grow(enrichments, len(conversationIDs))
	for _, id := range conversationIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		entry := rpc.FigaroInfoResponse{ID: id, State: "dormant", BoundPIDs: boundPIDs[id]}
		if req.IDsOnly {
			if meta, _ := h.angelus.Backend.Meta(id); meta != nil {
				entry.MessageCount = meta.MessageCount
				entry.TokensIn = meta.TokensIn
				entry.TokensOut = meta.TokensOut
				entry.CacheReadTokens = meta.CacheReadTokens
				entry.CacheWriteTokens = meta.CacheWriteTokens
			}
			entry.LastActive = h.angelus.Backend.LastTS(id)
		}
		result = append(result, entry)
		if !req.IDsOnly {
			enrichments = append(enrichments, listEnrichment{
				index:  len(result) - 1,
				ariaID: id,
			})
		}
	}

	if req.Global {
		reapedAt := h.angelus.reapedTimes()
		for _, n := range nodeList {
			if n.Kind == conversationKind {
				continue
			}
			if _, ok := seen[n.ID]; ok {
				continue
			}
			seen[n.ID] = struct{}{}
			entry := rpc.FigaroInfoResponse{ID: n.ID, State: "anchor", BoundPIDs: boundPIDs[n.ID]}
			if n.Kind == string(store.KindForm) {
				entry.State = "form"
				entry.LastActive = h.angelus.Backend.LastTS(n.ID)
				entry.ReapedAt = reapedAt[n.ID]
				if l, ok := h.formListing(n.ID); ok {
					entry.Name, entry.TargetAria = l.Name, l.Target
					entry.Sandbox = h.heldBoxNamed(l.Sandbox)
				}
			}
			result = append(result, entry)
		}
	}

	var refused unreadableRows
	var listedOnly map[string]bool
	if !scope.unchecked {
		var filtered []rpc.FigaroInfoResponse
		filtered, refused, listedOnly = h.readable(ctx, result)
		if len(filtered) != len(result) {
			result = filtered
			enrichments = pageEnrichments(result, enrichments)
		}
	}

	var nextBefore string
	if listBounded(req) {
		for i := range result {
			if result[i].State == "dormant" && result[i].LastActive == 0 && h.angelus.Backend != nil {
				result[i].LastActive = h.angelus.Backend.LastTS(result[i].ID)
			}
		}
		var err error
		if result, nextBefore, err = boundPage(result, req); err != nil {
			return rpc.ListResponse{}, err
		}
		enrichments = pageEnrichments(result, enrichments)
	}

	if !req.IDsOnly {
		h.enrichList(result, enrichments)
		vers := map[string][2]string{}
		for i := range result {
			h.fillFromNode(nodeByID, vers, &result[i])
		}
		h.fillTTL(result)
	}
	h.fillNames(result)
	h.fillRoles(result)
	for i := range result {
		if listedOnly[result[i].ID] {
			result[i] = result[i].ListingRow()
		}
	}

	if scope.unreaped && reaps == nil {
		result = unreaped(result)
	}
	return rpc.ListResponse{Figaros: result, NextBefore: nextBefore, Refused: refused.count, RefusedWhy: refused.why}, nil
}

func (a *Angelus) reapedTimes() map[string]int64 {
	out := map[string]int64{}
	if index, ok := a.Backend.(interface{ Reaped() []store.ReapedEntry }); ok {
		for _, e := range index.Reaped() {
			out[e.ID] = e.AtMS
		}
	}
	return out
}

type buriedAsker interface {
	Buried(id string) bool
}

func buriedIn(b store.Backend, id string) bool {
	asker, ok := b.(buriedAsker)
	return ok && asker.Buried(id)
}

func (h *handlers) nodesOnly(only map[string]bool, global bool) []store.NodeView {
	buried, _ := h.angelus.Backend.(buriedAsker)
	ids := make([]string, 0, len(only))
	for id := range only {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	nodes := make([]store.NodeView, 0, len(ids))
	for _, id := range ids {
		if _, linked := h.angelus.Backend.NodeLink(id); !linked {
			continue
		}
		n, ok := h.angelus.Backend.Node(id)
		if !ok || (buried != nil && buried.Buried(id)) {
			continue
		}
		if !global && n.Kind != conversationKind {
			continue
		}
		nodes = append(nodes, n)
	}
	return nodes
}

type roleNamer interface {
	RoleNamesByTarget() map[string][]string
}

func (h *handlers) fillRoles(result []rpc.FigaroInfoResponse) {
	namer, ok := h.angelus.Backend.(roleNamer)
	if !ok {
		return
	}
	byTarget := namer.RoleNamesByTarget()
	if len(byTarget) == 0 {
		return
	}
	for i := range result {
		if result[i].Node == "" {
			result[i].Roles = byTarget[result[i].ID]
		}
	}
}

type formLister interface {
	FormListing(formID string) (store.FormListing, bool)
}

func (h *handlers) formListing(id string) (store.FormListing, bool) {
	if lister, ok := h.angelus.Backend.(formLister); ok {
		if l, ready := lister.FormListing(id); ready {
			return l, true
		}
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return store.FormListing{}, false
	}
	get := func(key string) string {
		if v := snap.Lookup(key); v != nil {
			return *v
		}
		return ""
	}
	return store.FormListing{Name: get("name"), Target: get("target-aria"), Sandbox: get("system.sandbox")}, true
}

type ttlLister interface {
	TTLEntries() []store.TTLEntry
}

func (h *handlers) fillTTL(result []rpc.FigaroInfoResponse) {
	lister, ok := h.angelus.Backend.(ttlLister)
	if !ok {
		return
	}
	entries := lister.TTLEntries()
	if len(entries) == 0 {
		return
	}
	byID := make(map[string]store.TTLEntry, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
	}
	def := h.angelus.keepalive()
	for i := range result {
		e, ok := byID[result[i].ID]
		if !ok {
			continue
		}
		empty := e.ReapIfEmpty && result[i].MessageCount == 0 && len(result[i].BoundPIDs) == 0 && result[i].State == "dormant"
		if e.TTL == 0 && !empty {
			continue
		}
		last := h.angelus.Backend.LastTS(e.ID)
		if e.TTL > 0 {
			result[i].TTLMS = e.TTL.Milliseconds()
			result[i].ExpiresAt = e.DeadlineMS
			result[i].KeepaliveMS = e.KeepaliveOr(def).Milliseconds()
			result[i].ReapsAt = e.ReapsAt(def, last)
		}
		if empty && (result[i].ReapsAt == 0 || e.EmptyReapsAt(last) < result[i].ReapsAt) {
			result[i].ReapsAt = e.EmptyReapsAt(last)
		}
		if held, ok := h.angelus.held.get(e.ID); ok {
			result[i].HeldBy, result[i].HeldWhy, result[i].HeldSince = held.By, held.Why, held.Since.UnixMilli()
		}
	}
}

func (h *handlers) enrichList(result []rpc.FigaroInfoResponse, tasks []listEnrichment) {
	if len(tasks) == 0 {
		return
	}
	workers := min(8, len(tasks))
	limits := &limitMemo{byModel: map[[2]string]int{}}
	queue := make(chan listEnrichment)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range queue {
				entry := &result[task.index]
				meta, _ := h.angelus.Backend.Meta(task.ariaID)
				if meta != nil {
					h.fillFromMeta(meta, entry, limits)
				}
				entry.LastActive = h.angelus.Backend.LastTS(task.ariaID)
			}
		}()
	}
	for _, task := range tasks {
		queue <- task
	}
	close(queue)
	wg.Wait()
}

type limitMemo struct {
	mu      sync.Mutex
	byModel map[[2]string]int
}

func (h *handlers) contextLimit(m *limitMemo, provider, model string) int {
	key := [2]string{provider, model}
	m.mu.Lock()
	limit, ok := m.byModel[key]
	m.mu.Unlock()
	if ok {
		return limit
	}
	limit = h.angelus.Models.Limit(provider, model)
	m.mu.Lock()
	m.byModel[key] = limit
	m.mu.Unlock()
	return limit
}

func (h *handlers) fillFromMeta(meta *store.AriaMeta, entry *rpc.FigaroInfoResponse, limits *limitMemo) {
	entry.MessageCount = meta.MessageCount
	entry.TurnCount = meta.TurnCount
	entry.Kind = meta.Kind
	entry.TokensIn = meta.TokensIn
	entry.TokensOut = meta.TokensOut
	entry.CacheReadTokens = meta.CacheReadTokens
	entry.CacheWriteTokens = meta.CacheWriteTokens
	entry.ContextTokens = meta.ContextTokens
	entry.ContextLimit = h.contextLimit(limits, meta.Provider, meta.Model)
	entry.ContextExact = meta.ContextExact
	entry.Provider = meta.Provider
	entry.Model = meta.Model
	entry.Mantra = meta.Mantra
	entry.Cwd = meta.Cwd
	if meta.CreatedAtMS != 0 {
		entry.CreatedAt = meta.CreatedAtMS
	}
	entry.RetiredAt, entry.RetiredReason = meta.RetiredAtMS, meta.RetiredReason
	entry.ReapedAt = meta.ReapedAtMS
	entry.Unreaped = unreapedOf(meta)
	h.fillFanout(entry)
}

func (h *handlers) fillFanout(entry *rpc.FigaroInfoResponse) {
	b := h.angelus.fanoutCounts().budget(entry.ID)
	if b.capped {
		entry.FanUsed, entry.FanQuota = b.used, &b.quota
	}
}

func (h *handlers) fillFromNode(nodes map[string]store.NodeView, vers map[string][2]string, entry *rpc.FigaroInfoResponse) {
	n, ok := nodes[entry.ID]
	if !ok {
		return
	}
	entry.Vector = n.Vector
	entry.Trunk = n.Trunk
	entry.Parent = n.Parent
	entry.Present = n.Present
	entry.BranchedLT = n.BranchedLT
	if entry.Kind != form.KindLog {
		entry.Kind = n.Kind
	}
	if n.Kind == string(outfitKind) {
		entry.OutfitName = n.Outfit
		entry.OutfitVer = h.outfitVer(vers, n.Version, n.Outfit)
		return
	}
	if n.Outfit != "" {
		entry.OutfitName = n.Outfit
		entry.OutfitVer = h.outfitVer(vers, n.Version, n.Outfit)
	}
}

func unreapedOf(meta *store.AriaMeta) []string {
	if meta.Unreaped == "" {
		return nil
	}
	return strings.Split(meta.Unreaped, ",")
}
