package routed

import (
	"errors"
	"net/http"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
)

const chatgptNativeBase = "https://chatgpt.com/backend-api/codex"
const chatgptNativeCatalog = "/models?client_version=0.177.4"

func (p *Provider) catalogHTTPClient() *http.Client {
	if !p.nativeCatalog() {
		return catalogClient
	}
	client := *catalogClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func (p *Provider) nativeSnapshot(listed []catalog.Model, at time.Time) []models.CatalogSource {
	at = at.UTC().Truncate(time.Second)
	for i := range listed {
		e := &listed[i].Entry
		e.Discovery = &models.Discovery{State: "listed", Source: "chatgpt_native_models", Scope: "account_reported", FetchedAt: &at}
		e.Entitlement = &models.Entitlement{State: "unknown"}
		e.Adapter = &models.Adapter{State: "unknown", Reasons: []string{}, Protocol: "unknown", Evidence: []models.AdapterEvidence{}}
		e.Mark("rou2_discovery", models.SourceAPI)
		e.Mark("rou2_entitlement", models.SourceMapping)
		e.Mark("rou2_adapter", models.SourceMapping)
	}
	return []models.CatalogSource{{Upstream: p.Name(), Source: "chatgpt_native_models", Scope: "account_reported", FetchedAt: &at, ValidatedAt: &at, AttemptedAt: &at, Complete: true, Persistence: "memory"}}
}

func (p *Provider) nativeAttempt(generation, attempt uint64) {
	if !p.nativeCatalog() {
		return
	}
	c := p.cat
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || attempt < c.completed {
		return
	}
	sources := append([]models.CatalogSource(nil), c.sources...)
	if len(sources) == 0 {
		sources = []models.CatalogSource{{Upstream: p.Name(), Source: "chatgpt_native_models", Scope: "account_reported", Persistence: "memory"}}
	}
	at := p.now().UTC().Truncate(time.Second)
	for i := range sources {
		sources[i].AttemptedAt = &at
	}
	c.sources = sources
}

func (p *Provider) nativeFailure(err error, generation, attempt uint64) {
	if !p.nativeCatalog() {
		return
	}
	code := "upstream_unavailable"
	var failure *catalogScopeError
	if errors.As(err, &failure) {
		code = failure.Code
	}
	c := p.cat
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || attempt < c.completed {
		return
	}
	c.completed = attempt
	sources := append([]models.CatalogSource(nil), c.sources...)
	if len(sources) == 0 {
		sources = []models.CatalogSource{{Upstream: p.Name(), Source: "chatgpt_native_models", Scope: "account_reported", Persistence: "memory"}}
	}
	at := p.now().UTC().Truncate(time.Second)
	for i := range sources {
		value := code
		sources[i].ErrorCode = &value
		sources[i].AttemptedAt = &at
		sources[i].Stale = true
	}
	c.sources = sources
}

func (p *Provider) catalogHeaders() map[string]string {
	if !p.nativeCatalog() {
		return p.spec.Headers
	}
	headers := p.spec.headersFor(Responses)
	for name := range headers {
		if http.CanonicalHeaderKey(name) == "Openai-Beta" || http.CanonicalHeaderKey(name) == "Content-Type" {
			delete(headers, name)
		}
	}
	return headers
}
