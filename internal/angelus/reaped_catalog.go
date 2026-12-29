package angelus

import (
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

const reapedCatalogEvery = 5 * time.Second

type reapedIndex interface {
	Reaped() []store.ReapedEntry
	OnReapedChange(fn func())
}

type reapedCatalog struct {
	form *store.Form

	mu    sync.Mutex
	stale bool
	due   bool
	built time.Time

	building sync.Mutex
}

func (h *handlers) startReapedForm() {
	idx, ok := h.angelus.Backend.(reapedIndex)
	if !ok {
		return
	}
	h.reaped.form = store.NewMemForm()
	h.reaped.stale = true
	idx.OnReapedChange(h.reapedMoved)
	h.angelus.onBudgetChange(h.reapedMoved)
}

func (h *handlers) reapedIsFollowed() bool {
	hb := h.angelus.Hubs.get(rpc.ReapedFormID)
	return hb != nil && hb.Attached() > 0
}

func (h *handlers) reapedMoved() {
	c := &h.reaped
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stale = true
	if c.due || !h.reapedIsFollowed() {
		return
	}
	c.due = true
	time.AfterFunc(time.Until(c.built.Add(reapedCatalogEvery)), func() {
		c.mu.Lock()
		c.due = false
		c.mu.Unlock()
		h.angelus.Go("reaped-catalog", h.settleReapedForm)
	})
}

func (h *handlers) settleReapedForm() {
	c := &h.reaped
	if c.form == nil {
		return
	}
	c.building.Lock()
	defer c.building.Unlock()
	c.mu.Lock()
	stale := c.stale
	c.stale = false
	c.mu.Unlock()
	if !stale {
		return
	}
	h.drawReapedForm()
	c.mu.Lock()
	c.built = time.Now()
	c.mu.Unlock()
}

func (h *handlers) drawReapedForm() {
	keys := map[string]json.RawMessage{}
	put := func(k string, v any) {
		raw, _ := json.Marshal(v)
		keys[k] = raw
	}
	groups := h.angelus.reapedGroups()
	sizes := h.angelus.reapedGroupBytes(groups)
	over := h.angelus.overBudgetSet()
	var total int64
	for _, g := range groups {
		base := "items." + g.root + "."
		put(base+"nodes", g.nodes)
		put(base+"bytes", sizes[g.root])
		total += sizes[g.root]
		if g.by != "" {
			put(base+"by", g.by)
		}
		if g.atMS > 0 {
			put(base+"at", g.atMS)
			if grace, capped := h.angelus.reapedCapOf(g); capped {
				put(base+"purge_at", g.purgeAt(grace).UnixMilli())
			}
		}
		if over[g.root] {
			put(base+"over_budget", true)
		}
		if meta, _ := h.angelus.Backend.Meta(g.root); meta != nil && meta.Mantra != "" {
			put(base+"mantra", meta.Mantra)
		}
	}
	if grace, capped := h.config.ReapedAgeCap(); capped {
		put("grace_hours", strconv.Itoa(int(grace/time.Hour)))
	}
	if budget := h.config.ReapedBudget(); budget > 0 {
		put("budget_mb", budget>>20)
		put("min_hours", int(h.config.ReapedMinAge()/time.Hour))
	}
	put("bytes", total)
	cur, _ := h.reaped.form.Snapshot()
	next := form.Snapshot{}.Apply(form.Build(form.Snapshot{}, keys, nil))
	if patch := next.Diff(cur); !patch.IsIdentity() {
		_, _, _ = h.reaped.form.ApplyEffect(patch, 0)
	}
}
