package routed

import (
	"path"

	apimodels "github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/provider"
)

var effortsTheCatalogMisses = map[string][]string{
	"kimi-k3.1-pro": {"low", "high", "max"},
	"glm-5.2":       {"none", "high", "max"},
}

func deniesReasoning(e apimodels.Entry) bool { return e.Reasoning != nil && !*e.Reasoning }

func (p *Provider) listedEfforts(model string) []string {
	for _, m := range p.cat.current().listed {
		if m.ID == model {
			return m.AcceptedEfforts
		}
	}
	return nil
}

func (p *Provider) chatEffort(model string, in provider.SendInput) string {
	if in.EffortInModel {
		return ""
	}
	accepted := p.listedEfforts(model)
	if entry, _ := p.entry(model); deniesReasoning(entry) {
		if accepted = effortsTheCatalogMisses[path.Base(model)]; accepted == nil {
			return ""
		}
	}
	effort, _ := p.resolveEffort(snapshotEffort(in.Snapshot), accepted, len(accepted) > 0)
	return effort
}
