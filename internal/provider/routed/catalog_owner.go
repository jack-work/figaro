package routed

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	route         string
	configuration [sha256.Size]byte
	id            string
}

var catalogOwnerIDs atomic.Uint64

var catalogOwners sync.Map

var catalogSalt = rand.Text()

var catalogClock = time.Now

const catalogIdle = 24 * time.Hour

func catalogOwnerFor(resolver auth.TokenResolver, spec Spec) *catalogOwner {
	route := spec.Name + "\x00" + strings.TrimRight(spec.BaseURL(), "/")
	configuration, _ := json.Marshal(struct {
		Catalog      string
		Mapping      catalog.Mapping
		Overrides    map[string]catalog.Override
		Headers      map[string]string
		Transport    map[string]string
		AuthOptional bool
	}{spec.Catalog, spec.Mapping, spec.Overrides, spec.Headers, spec.TransportHeaders[Responses], spec.AuthOptional})
	digest := sha256.Sum256([]byte(catalogSalt + "\x00" + route + "\x00" + string(configuration)))
	if held, ok := resolver.(*catalogOwner); ok {
		if held.route == route && held.configuration == digest {
			held.cache.used.Store(catalogClock().UnixNano())
			return held
		}
		resolver = held.original
	}
	original := resolver
	if spec.AuthOptional {
		resolver = auth.Optional(resolver)
	}
	shared, loaded := catalogOwners.LoadOrStore(digest, newOwnerCache(route, spec.accountScoped))
	cache := shared.(*catalogCache)
	now := catalogClock().UnixNano()
	cache.used.Store(now)
	if !loaded {
		catalogOwners.Range(func(key, value any) bool {
			if key != digest && now-value.(*catalogCache).used.Load() > int64(catalogIdle) {
				catalogOwners.CompareAndDelete(key, value)
			}
			return true
		})
	}
	return newOwnerFor(&catalogOwner{inner: resolver, original: original, cache: cache, route: route, configuration: digest})
}

func newOwnerFor(o *catalogOwner) *catalogOwner {
	o.id = strconv.FormatUint(catalogOwnerIDs.Add(1), 10)
	cache := o.cache
	runtime.AddCleanup(o, func(id string) { cache.forgetOwner(id) }, o.id)
	return o
}

func newOwnerCache(route string, accountScoped bool) *catalogCache {
	cache := newCatalogCache(nil)
	cache.upstream = strings.SplitN(route, "\x00", 2)[0]
	cache.native = accountScoped
	if accountScoped {
		_ = cache.apply(cache.current(), newCatalogWrite().put(keyRejected, true))
	}
	return cache
}

func newCatalogOwner(inner auth.TokenResolver, route string) *catalogOwner {
	return newOwnerFor(&catalogOwner{inner: inner, original: inner, cache: newOwnerCache(route, strings.HasSuffix(route, "\x00"+chatgptNativeBase)), route: route})
}

func (o *catalogOwner) Resolve() (string, error) {
	c := o.cache
	ticket := c.tickets.Add(1)
	c.resolving.Add(1)
	token, err := o.inner.Resolve()
	notify, sources, generation := c.acceptResolve(o.id, ticket, token, err)
	c.resolving.Add(-1)
	if notify != nil {
		notify(generation, sources)
	}
	return token, err
}

func (c *catalogCache) digest(token string) string {
	sum := sha256.Sum256([]byte(catalogSalt + "\x00" + token))
	return hex.EncodeToString(sum[:])
}

func (c *catalogCache) acceptResolve(ownerID string, ticket uint64, token string, err error) (func(uint64, []models.CatalogSource), []models.CatalogSource, uint64) {
	digest := ""
	if err == nil {
		digest = c.digest(token)
	}
	for {
		v := c.current()
		w := newCatalogWrite().holds(keyGeneration, v)
		generation, credential, has, unstable := v.generation, v.credential, v.hasCredential, v.unstable
		var notify func(uint64, []models.CatalogSource)
		var sources []models.CatalogSource
		rotated := false
		if ticket > v.accepted {
			w.below(keyAccepted, ticket).put(keyAccepted, ticket)
			_, signIn := auth.SignInNeeded(err)
			if c.native && (signIn || (err == nil && has && digest != credential)) {
				code := "discovery_unavailable"
				if signIn {
					code = "authentication_required"
				}
				if err == nil {
					now := catalogClock()
					if !v.changedAt.IsZero() && now.Sub(v.changedAt) < catalogChurn {
						unstable = true
					}
					w.put(keyChangedAt, nanos(now))
				}
				rotated = true
				generation, sources, notify = c.rotation(w, v, code, unstable)
			} else if unstable && err == nil && has && digest == credential && catalogClock().Sub(v.changedAt) >= catalogChurn {
				unstable = false
			}
			if err == nil {
				credential, has = digest, true
				w.put(keyCredential, digest)
			}
			w.put(keyUnstable, unstable)
		}
		mark := ownerMark{generation: generation, valid: err == nil && has && digest == credential}
		held, known := v.owners[ownerID]
		if !rotated && credential == v.credential && has == v.hasCredential && unstable == v.unstable && known && held == mark {
			if ticket <= v.accepted || c.resolving.Load() == 1 {
				return nil, nil, 0
			}
		}
		c.markOwner(w, ownerID, mark)
		err := c.apply(v, w)
		if err == nil {
			if rotated {
				c.tried.Store(0)
				return notify, sources, generation
			}
			return nil, nil, 0
		}
		if !isGuard(err) {
			return nil, nil, 0
		}
	}
}

func (c *catalogCache) markOwner(w *catalogWrite, ownerID string, mark ownerMark) {
	w.put(branchOwners+"."+ownerID+".generation", mark.generation).put(branchOwners+"."+ownerID+".valid", mark.valid)
}

func (c *catalogCache) forgetOwner(ownerID string) {
	v := c.current()
	if _, ok := v.owners[ownerID]; ok {
		_ = c.apply(v, newCatalogWrite().drop(branchOwners+"."+ownerID))
	}
}

func (o *catalogOwner) Invalidate(token string) error {
	err := o.inner.Invalidate(token)
	c := o.cache
	if !c.native {
		return err
	}
	digest := c.digest(token)
	for {
		v := c.current()
		if v.hasCredential && digest != v.credential {
			return err
		}
		ticket := c.tickets.Add(1)
		w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v).
			below(keyAccepted, ticket).put(keyAccepted, ticket)
		generation, sources, notify := c.rotation(w, v, "authentication_required", v.unstable)
		w.drop(keyCredential).put(branchOwners+"."+o.id+".valid", false)
		applied := c.apply(v, w)
		if applied == nil {
			c.tried.Store(0)
			if notify != nil {
				notify(generation, sources)
			}
			return err
		}
		if !isGuard(applied) {
			return err
		}
	}
}

func (c *catalogCache) rotation(w *catalogWrite, v *catalogView, code string, unstable bool) (uint64, []models.CatalogSource, func(uint64, []models.CatalogSource)) {
	generation := v.generation + 1
	sources := append([]models.CatalogSource(nil), v.sources...)
	if len(sources) == 0 {
		sources = c.defaultSources()
	}
	for i := range sources {
		value := code
		sources[i].ErrorCode = &value
		sources[i].Stale = true
	}
	w.hold(c, keySources, sources)
	w.replaces(v)
	rejected := c.native && (!unstable || code == "authentication_required")
	w.put(keyGeneration, generation).put(keyListing, 0).put(keyHasListed, false).
		put(keyEtag, "").put(keyFetched, 0).put(keyValidated, 0).put(keyRejected, rejected).
		drop(branchRemembered, branchWithdrawn, branchEvidence, branchOverlay, keyWithdrawAll)
	c.failureMark(w, code)
	if !c.native || (unstable && code != "authentication_required") {
		return generation, sources, nil
	}
	if notify := c.invalidate.Load(); notify != nil {
		return generation, sources, *notify
	}
	return generation, sources, nil
}

func (o *catalogOwner) credentialGeneration(token string) (uint64, error) {
	c := o.cache
	for {
		v := c.current()
		if !c.native {
			return v.generation, nil
		}
		var mark ownerMark
		var answer uint64
		var refusal error
		switch {
		case v.unstable:
			mark, answer = ownerMark{generation: v.owners[o.id].generation}, v.generation
		case !v.hasCredential || c.digest(token) != v.credential:
			mark, refusal = ownerMark{generation: v.owners[o.id].generation}, &catalogScopeError{Code: "discovery_unavailable"}
		default:
			mark, answer = ownerMark{generation: v.generation, valid: true}, v.generation
		}
		if held, ok := v.owners[o.id]; ok && held == mark {
			return answer, refusal
		}
		w := newCatalogWrite().holds(keyGeneration, v).holds(keyCredential, v)
		c.markOwner(w, o.id, mark)
		err := c.apply(v, w)
		if err == nil || !isGuard(err) {
			return answer, refusal
		}
	}
}

func (p *Provider) SetCatalogInvalidation(notify func(uint64, []models.CatalogSource)) {
	p.cat.invalidate.Store(&notify)
}

func (p *Provider) CatalogAuthority() (uint64, bool) {
	if p.spec.Catalog == "" {
		return 0, true
	}
	v := p.cat.current()
	return v.generation, !v.rejected
}

func (p *Provider) validateCatalogOwner() (uint64, error) {
	token, err := p.owner.Resolve()
	if err != nil {
		return 0, err
	}
	return p.owner.credentialGeneration(token)
}

func (p *Provider) nativeCatalog() bool {
	return p.spec.accountScoped
}

const catalogChurn = time.Minute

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
	code := "authentication_required"
	if status == 403 {
		code = "permission_denied"
	}
	c := p.cat
	for c.native {
		v := c.current()
		if v.generation != generation {
			break
		}
		w := newCatalogWrite().holds(keyGeneration, v).holds(keyUnstable, v)
		current, sources, notify := c.rotation(w, v, code, v.unstable)
		err := c.apply(v, w)
		if err == nil {
			c.tried.Store(0)
			if notify != nil {
				notify(current, sources)
			}
			break
		}
		if !isGuard(err) {
			break
		}
	}
	return &catalogScopeError{Code: code}
}
