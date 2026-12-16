package modelcat

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/formguard"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type catalogWithdrawal struct {
	Epoch      uint64                 `json:"epoch"`
	Generation uint64                 `json:"generation"`
	Sources    []models.CatalogSource `json:"sources"`
}

type catalogPublisher interface {
	SetCatalogInvalidation(func(uint64, []models.CatalogSource))
	CatalogAuthority() (uint64, bool)
}

type publisherAuthority struct {
	snap       form.Snapshot
	epoch      uint64
	generation uint64
	current    bool
	withdrawal *catalogWithdrawal
}

func authorityKey(name, field string) string {
	return hex.EncodeToString([]byte(name)) + "." + field
}

func (c *Catalog) publisherState(name string) publisherAuthority {
	snap, _ := c.authority.Present()
	a := publisherAuthority{snap: snap}
	if raw, ok := snap.Get(authorityKey(name, "epoch")); ok {
		a.epoch, _ = strconv.ParseUint(string(raw), 10, 64)
	}
	if raw, ok := snap.Get(authorityKey(name, "generation")); ok {
		a.generation, _ = strconv.ParseUint(string(raw), 10, 64)
	}
	if raw, ok := snap.Get(authorityKey(name, "current")); ok {
		a.current = string(raw) == "true"
	}
	if raw, ok := snap.Get(authorityKey(name, "withdrawal")); ok {
		var text string
		var w catalogWithdrawal
		if json.Unmarshal(raw, &text) == nil && json.Unmarshal([]byte(text), &w) == nil {
			a.withdrawal = &w
		}
	}
	return a
}

type authorityWrite struct {
	name   string
	set    map[string]json.RawMessage
	remove []string
	guards []formguard.Guard
}

func (a publisherAuthority) write(name string) *authorityWrite {
	w := &authorityWrite{name: name, set: map[string]json.RawMessage{}}
	for _, field := range []string{"epoch", "generation", "current", "withdrawal"} {
		key := authorityKey(name, field)
		if raw, ok := a.snap.Get(key); ok {
			w.guards = append(w.guards, formguard.Guard{Key: key, Present: true, Equal: raw})
		} else {
			w.guards = append(w.guards, formguard.Guard{Key: key, Present: true, Absent: true})
		}
	}
	return w
}

func (w *authorityWrite) put(field string, value any) *authorityWrite {
	raw, _ := json.Marshal(value)
	w.set[authorityKey(w.name, field)] = raw
	return w
}

func (w *authorityWrite) withdraw(value *catalogWithdrawal) *authorityWrite {
	if value == nil {
		w.remove = append(w.remove, authorityKey(w.name, "withdrawal"))
		return w
	}
	text, _ := json.Marshal(value)
	return w.put("withdrawal", string(text))
}

func (c *Catalog) settle(a publisherAuthority, w *authorityWrite) (bool, error) {
	if c.beforeAuthority != nil {
		c.beforeAuthority()
	}
	patch := form.Build(a.snap, w.set, w.remove)
	if patch.IsIdentity() {
		return true, nil
	}
	_, err := c.authority.ApplyWrite(store.FormWrite{Present: patch, Guards: w.guards})
	if errors.Is(err, formguard.ErrGuard) {
		return false, nil
	}
	return err == nil, err
}

func (c *Catalog) bindCatalogPublisher(name string, prov provider.Provider) (catalogPublisher, uint64) {
	publisher, ok := prov.(catalogPublisher)
	var epoch uint64
	for {
		a := c.publisherState(name)
		epoch = a.epoch + 1
		if done, err := c.settle(a, a.write(name).put("epoch", epoch).put("generation", 0).put("current", false).withdraw(nil)); done || err != nil {
			break
		}
	}
	if !ok {
		return nil, epoch
	}
	publisher.SetCatalogInvalidation(func(generation uint64, sources []models.CatalogSource) {
		for {
			a := c.publisherState(name)
			if a.epoch != epoch || generation < a.generation || (generation == a.generation && a.current) {
				return
			}
			done, err := c.settle(a, a.write(name).put("current", false).put("generation", generation).
				withdraw(&catalogWithdrawal{Epoch: epoch, Generation: generation, Sources: sources}))
			if err != nil {
				return
			}
			if done {
				break
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed {
			return
		}
		c.start(name, c.state(name))
	})
	return publisher, epoch
}

func (c *Catalog) acceptCatalogPublisher(name string, publisher catalogPublisher, epoch uint64) bool {
	if publisher == nil {
		return true
	}
	generation, current := publisher.CatalogAuthority()
	for {
		a := c.publisherState(name)
		if a.epoch != epoch || generation < a.generation {
			return false
		}
		w := a.write(name).put("generation", generation).put("current", current)
		if current && a.withdrawal != nil && a.withdrawal.Generation <= generation {
			w.withdraw(nil)
		}
		done, err := c.settle(a, w)
		if err != nil {
			return false
		}
		if done {
			return current
		}
	}
}

func (c *Catalog) takeWithdrawal(name string) *catalogWithdrawal {
	for {
		a := c.publisherState(name)
		if a.withdrawal == nil {
			return nil
		}
		done, err := c.settle(a, a.write(name).withdraw(nil))
		if err != nil {
			return nil
		}
		if done {
			return a.withdrawal
		}
	}
}

func (c *Catalog) withdrawalPending(name string) bool {
	return c.publisherState(name).withdrawal != nil
}

func (c *Catalog) withdrawCatalog(name string, withdrawal *catalogWithdrawal) {
	if withdrawal == nil {
		return
	}
	cur := c.current(name)
	cur.Node = models.Node{}
	sources := withdrawal.Sources
	if len(sources) == 0 {
		sources = append([]models.CatalogSource(nil), cur.Catalogs...)
		for i := range sources {
			code := "discovery_unavailable"
			sources[i].ErrorCode = &code
			sources[i].Stale = true
		}
	}
	cur.Catalogs = sources
	cur.Error = "catalog: discovery_unavailable"
	cur.RefreshedAt = 0
	c.publish(name, cur)
	c.publishPlanUsage(name, nil)
}

func withdrawFailedSources(flat map[string]models.Entry, published, failed []models.CatalogSource) map[string]models.Entry {
	before := map[string]models.CatalogSource{}
	for _, s := range published {
		before[s.Upstream] = s
	}
	for _, s := range failed {
		prev, accepted := before[s.Upstream]
		reset := !s.Complete && s.FetchedAt == nil && s.ValidatedAt == nil
		if !accepted || prev.FetchedAt == nil || (!s.Quarantined() && !reset) {
			continue
		}
		for id := range flat {
			if len(published) == 1 || strings.HasPrefix(id, s.Upstream+models.RouteSep) {
				delete(flat, id)
			}
		}
	}
	return flat
}

func (c *Catalog) markHistorical() {
	snap, _ := c.form.Snapshot()
	provs, _ := models.Providers(snap)
	names := make([]string, 0, len(provs))
	for name := range provs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := provs[name]
		memory := map[string]bool{}
		for i, s := range p.Catalogs {
			if s.Persistence == "memory" {
				memory[s.Upstream] = true
				p.Catalogs[i].Stale = true
			}
		}
		if len(memory) == 0 {
			continue
		}
		flat := p.Flat()
		for id, e := range flat {
			upstream, _, _ := strings.Cut(id, models.RouteSep)
			if e.Discovery == nil || (len(p.Catalogs) > 1 && !memory[upstream]) {
				continue
			}
			discovery := *e.Discovery
			discovery.Stale = true
			e.Discovery = &discovery
			flat[id] = e
		}
		p.Node = models.NewNode(flat)
		p.RefreshedAt = 0
		c.publish(name, p)
	}
}
