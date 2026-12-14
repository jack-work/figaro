package routed

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/catalog"
)

type catalogScopeError struct {
	Code  string
	HTTP  int
	Cause error
}

func (e *catalogScopeError) Error() string {
	if e.HTTP != 0 {
		return fmt.Sprintf("catalog: %s (HTTP %d)", e.Code, e.HTTP)
	}
	return "catalog: " + e.Code
}

func (e *catalogScopeError) Unwrap() error { return e.Cause }

type catalogOwner struct {
	inner         auth.TokenResolver
	original      auth.TokenResolver
	cache         *catalogCache
	scope         string
	route         string
	configuration []byte
}

func catalogOwnerFor(resolver auth.TokenResolver, spec Spec) *catalogOwner {
	route := spec.Name + "\x00" + strings.TrimRight(spec.BaseURL(), "/")
	configuration, _ := json.Marshal(struct {
		Catalog      string
		Mapping      catalog.Mapping
		Overrides    map[string]catalog.Override
		Headers      map[string]string
		AuthOptional bool
	}{spec.Catalog, spec.Mapping, spec.Overrides, spec.Headers, spec.AuthOptional})
	if held, ok := resolver.(*catalogOwner); ok {
		if held.route == route && bytes.Equal(held.configuration, configuration) {
			return held
		}
		resolver = held.original
	}
	original := resolver
	if spec.AuthOptional {
		resolver = auth.Optional(resolver)
	}
	owner := newCatalogOwner(resolver, route)
	owner.original = original
	owner.configuration = configuration
	return owner
}

func newCatalogOwner(inner auth.TokenResolver, route string) *catalogOwner {
	cache := newCatalogCache(nil)
	cache.upstream = strings.SplitN(route, "\x00", 2)[0]
	cache.native = strings.HasSuffix(route, "\x00"+chatgptNativeBase)
	cache.rejected = cache.native
	return &catalogOwner{inner: inner, original: inner, cache: cache, scope: rand.Text(), route: route}
}

func (o *catalogOwner) Resolve() (string, error) {
	c := o.cache
	c.mu.Lock()
	c.issued++
	ticket := c.issued
	c.mu.Unlock()
	token, err := o.inner.Resolve()
	var notify func(uint64, []models.CatalogSource)
	var sources []models.CatalogSource
	var generation uint64
	c.mu.Lock()
	if ticket > c.accepted {
		c.accepted = ticket
		if err != nil || (c.hasCredential && token != c.credential) {
			code := "discovery_unavailable"
			if _, needsSignIn := auth.SignInNeeded(err); needsSignIn {
				code = "authentication_required"
			}
			notify, sources, generation = c.rotateLocked(code)
		}
		if err == nil {
			c.credential, c.hasCredential = token, true
		}
	}
	c.mu.Unlock()
	if notify != nil {
		notify(generation, sources)
	}
	return token, err
}

func (o *catalogOwner) Invalidate(token string) error {
	c := o.cache
	c.mu.Lock()
	var notify func(uint64, []models.CatalogSource)
	var sources []models.CatalogSource
	var generation uint64
	if !c.hasCredential || token == c.credential {
		c.issued++
		c.accepted = c.issued
		notify, sources, generation = c.rotateLocked("authentication_required")
		c.hasCredential = false
		c.credential = ""
	}
	c.mu.Unlock()
	if notify != nil {
		notify(generation, sources)
	}
	return o.inner.Invalidate(token)
}

func (c *catalogCache) rotateLocked(code string) (func(uint64, []models.CatalogSource), []models.CatalogSource, uint64) {
	c.generation++
	sources := append([]models.CatalogSource(nil), c.sources...)
	if len(sources) == 0 {
		source, scope := "provider_models", "unproven"
		if c.native {
			source, scope = "chatgpt_native_models", "account_reported"
		}
		sources = []models.CatalogSource{{Upstream: c.upstream, Source: source, Scope: scope, Persistence: "memory"}}
	}
	for i := range sources {
		value := code
		sources[i].ErrorCode = &value
		sources[i].Stale = true
	}
	c.sources = sources
	c.entries = map[string]models.Entry{}
	c.authorized, c.withdrawals = nil, nil
	c.listed, c.etag = nil, ""
	c.fetched, c.validated, c.tried = time.Time{}, time.Time{}, time.Time{}
	c.lastErr = &catalogScopeError{Code: code}
	c.rejected = true
	return c.invalidate, sources, c.generation
}

func (o *catalogOwner) credentialGeneration(token string) (uint64, error) {
	c := o.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasCredential || token != c.credential {
		return 0, &catalogScopeError{Code: "discovery_unavailable"}
	}
	return c.generation, nil
}

func (p *Provider) SetCatalogInvalidation(notify func(uint64, []models.CatalogSource)) {
	p.cat.mu.Lock()
	p.cat.invalidate = notify
	p.cat.mu.Unlock()
}

func (p *Provider) CatalogAuthority() (uint64, bool) {
	if p.spec.Catalog == "" {
		return 0, true
	}
	p.cat.mu.Lock()
	defer p.cat.mu.Unlock()
	return p.cat.generation, !p.cat.rejected
}

func (p *Provider) validateCatalogOwner() (uint64, error) {
	token, err := p.owner.Resolve()
	if err != nil {
		return 0, err
	}
	return p.owner.credentialGeneration(token)
}

func (p *Provider) nativeCatalog() bool {
	return p.base() == chatgptNativeBase
}

func (p *Provider) catalogOwnerError(status int, generation uint64) error {
	if status != 401 && status != 403 {
		code := "invalid_response"
		switch {
		case status == 429:
			code = "rate_limited"
		case status == 404 || status == 405:
			code = "discovery_unavailable"
		case status >= 500:
			code = "upstream_unavailable"
		}
		return &catalogScopeError{Code: code, HTTP: status}
	}
	c := p.cat
	c.mu.Lock()
	var notify func(uint64, []models.CatalogSource)
	var sources []models.CatalogSource
	var current uint64
	code := "authentication_required"
	if status == 403 {
		code = "permission_denied"
	}
	if c.generation == generation {
		notify, sources, current = c.rotateLocked(code)
	}
	c.mu.Unlock()
	if notify != nil {
		notify(current, sources)
	}
	return &catalogScopeError{Code: code}
}
