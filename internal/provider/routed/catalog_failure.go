package routed

import (
	"strings"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
)

func (c *catalogCache) attempt(generation uint64) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return 0, &catalogScopeError{Code: "discovery_unavailable"}
	}
	c.attempts++
	return c.attempts, nil
}

func (p *Provider) failedSourceEvidence(sources []models.CatalogSource, generation, attempt uint64) {
	c := p.cat
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || attempt < c.completed {
		return
	}
	c.completed = attempt
	withdrawn := map[string]bool{}
	eligible := map[string]bool{}
	for _, s := range c.authorized {
		eligible[s.Upstream] = true
	}
	clearValidator := false
	for _, source := range sources {
		reset := !source.Complete && source.FetchedAt == nil && source.ValidatedAt == nil
		if !eligible[source.Upstream] || (!source.Quarantined() && !reset) {
			continue
		}
		clearValidator = true
		for id := range c.entries {
			if len(c.authorized) == 1 || strings.HasPrefix(id, source.Upstream+"/") {
				withdrawn[id] = true
			}
		}
	}
	if clearValidator {
		c.etag = ""
	}
	if len(withdrawn) > 0 {
		entries := make(map[string]models.Entry, len(c.entries))
		for id, e := range c.entries {
			if !withdrawn[id] {
				entries[id] = e
			}
		}
		listed := make([]catalog.Model, 0, len(c.listed))
		for _, row := range c.listed {
			if !withdrawn[row.ID] {
				listed = append(listed, row)
			}
		}
		c.entries, c.listed = entries, listed
		for id := range withdrawn {
			c.withdrawals = append(c.withdrawals, id)
		}
	}
	merged := append([]models.CatalogSource(nil), c.sources...)
	for _, source := range sources {
		found := false
		for i := range merged {
			if merged[i].Upstream == source.Upstream {
				merged[i] = source
				found = true
				break
			}
		}
		if !found {
			merged = append(merged, source)
		}
	}
	c.sources = merged
}

func (p *Provider) CatalogWithdrawals() []string {
	p.cat.mu.Lock()
	defer p.cat.mu.Unlock()
	return append([]string(nil), p.cat.withdrawals...)
}
