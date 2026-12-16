package routed

import (
	"encoding/hex"

	"github.com/jack-work/figaro/api/models"
)

func (c *catalogCache) attempt(generation uint64) (uint64, error) {
	if c.current().generation != generation {
		return 0, &catalogScopeError{Code: "discovery_unavailable"}
	}
	return c.attempts.Add(1), nil
}

func (c *catalogCache) fenced(v *catalogView, generation, attempt uint64) *catalogWrite {
	if v.generation != generation || attempt < v.completed {
		return nil
	}
	return newCatalogWrite().holds(keyGeneration, v).below(keyCompleted, attempt+1)
}

func (p *Provider) failedSourceEvidence(sources []models.CatalogSource, generation, attempt uint64) {
	c := p.cat
	for {
		v := c.current()
		w := c.fenced(v, generation, attempt)
		if w == nil {
			return
		}
		w.holds(keyListing, v).put(keyCompleted, attempt)
		eligible := map[string]bool{}
		for _, s := range v.authorized {
			eligible[s.Upstream] = true
		}
		seq := c.refs.Add(1)
		for _, source := range sources {
			reset := !source.Complete && source.FetchedAt == nil && source.ValidatedAt == nil
			if !eligible[source.Upstream] || (!source.Quarantined() && !reset) {
				continue
			}
			w.put(keyEtag, "")
			if len(v.authorized) == 1 {
				w.put(keyWithdrawAll, seq)
			} else {
				w.put(branchWithdrawn+"."+hex.EncodeToString([]byte(source.Upstream)), seq)
			}
		}
		for _, source := range sources {
			hexed := hex.EncodeToString([]byte(source.Upstream))
			w.hold(c, branchEvidence+"."+hexed, source)
			w.supersedes = append(w.supersedes, v.evidenceRefs[hexed])
		}
		err := c.apply(v, w)
		if err == nil || !isGuard(err) {
			return
		}
	}
}
