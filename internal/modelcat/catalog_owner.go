package modelcat

import (
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/provider"
	"sort"
	"strings"
)

type catalogWithdrawal struct {
	epoch      uint64
	generation uint64
	sources    []models.CatalogSource
}

type catalogPublisher interface {
	SetCatalogInvalidation(func(uint64, []models.CatalogSource))
	CatalogAuthority() (uint64, bool)
}

func (c *Catalog) bindCatalogPublisher(name string, prov provider.Provider) (catalogPublisher, uint64) {
	publisher, ok := prov.(catalogPublisher)
	c.mu.Lock()
	st := c.state(name)
	st.publisherEpoch++
	epoch := st.publisherEpoch
	st.publisherGeneration = 0
	st.publisherCurrent = false
	st.withdrawal = nil
	c.mu.Unlock()
	if !ok {
		return nil, epoch
	}
	publisher.SetCatalogInvalidation(func(generation uint64, sources []models.CatalogSource) {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.state(name)
		if c.closed || st.publisherEpoch != epoch || generation < st.publisherGeneration || (generation == st.publisherGeneration && st.publisherCurrent) {
			return
		}
		st.publisherCurrent = false
		st.publisherGeneration = generation
		st.withdrawal = &catalogWithdrawal{epoch: epoch, generation: generation, sources: sources}
		c.start(name, st)
	})
	return publisher, epoch
}

func (c *Catalog) acceptCatalogPublisher(name string, publisher catalogPublisher, epoch uint64) bool {
	if publisher == nil {
		return true
	}
	generation, current := publisher.CatalogAuthority()
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.state(name)
	if st.publisherEpoch != epoch || generation < st.publisherGeneration {
		return false
	}
	st.publisherGeneration = generation
	st.publisherCurrent = current
	if current && st.withdrawal != nil && st.withdrawal.generation <= generation {
		st.withdrawal = nil
	}
	return current
}

func (c *Catalog) withdrawCatalog(name string, withdrawal *catalogWithdrawal) {
	if withdrawal == nil {
		return
	}
	cur := c.current(name)
	cur.Node = models.Node{}
	sources := withdrawal.sources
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
