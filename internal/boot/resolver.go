package boot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	hush "github.com/jack-work/hush/client"
	"github.com/jack-work/hush/managed"

	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/config"
	providerPkg "github.com/jack-work/figaro/internal/provider"

	_ "github.com/jack-work/figaro/internal/provider/anthropic"
	_ "github.com/jack-work/figaro/internal/provider/copilot"
	_ "github.com/jack-work/figaro/internal/provider/meta"
	_ "github.com/jack-work/figaro/internal/provider/routed"
)

func BuildResolver(loaded *config.Loaded, providerName string) (auth.TokenResolver, error) {
	if cred, err := CredOf(loaded, providerName); err != nil || cred != nil {
		if err != nil {
			return nil, err
		}
		return CredResolver(*cred)
	}
	r, err := buildResolver(loaded, providerName)
	if err != nil {
		return nil, err
	}
	return &revivingResolver{inner: r, gone: hushAgentGone, revive: reviveUsedHush}, nil
}

func buildResolver(loaded *config.Loaded, providerName string) (auth.TokenResolver, error) {
	if name, err := ServiceTokenOf(loaded, providerName); err != nil || name != "" {
		if err != nil {
			return nil, err
		}
		return ServiceToken(loaded, name)
	}
	reg := providerPkg.Lookup(providerName)
	if exchanges(loaded, reg) {
		return &exchangeResolver{loaded: loaded, reg: reg, name: providerName, address: addressed(loaded, providerName, nil)}, nil
	}

	pf := &providerAuthFile{loaded: loaded, name: providerName}
	strategies := append(EnvironmentStrategies(reg), fileStrategies(pf)...)
	strategies = append(strategies, storedKey(pf)...)
	if reg != nil && reg.HasOAuth {
		strategies = append(strategies, addressed(loaded, providerName, &hushStrategy{build: func(c *hush.Client) auth.CredentialStrategy {
			return &auth.OAuth{Hush: c, Name: providerName}
		}}))
	}
	return &auth.Aggregate{Strategies: strategies, Unsigned: func() error { return notSignedIn(loaded, providerName) }}, nil
}

func fileStrategies(pf *providerAuthFile) []auth.CredentialStrategy {
	out := []auth.CredentialStrategy{&configuredKeyFile{file: pf}}
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		out = append(out, &auth.File{Path: filepath.Join(dir, pf.name)})
	}
	return out
}

type configuredKeyFile struct {
	file *providerAuthFile
}

func (c *configuredKeyFile) TryResolve() (string, bool, error) {
	pa, err := c.file.load()
	if err != nil || pa.APIKeyFile == "" {
		return "", false, err
	}
	path := pa.APIKeyFile
	if !filepath.IsAbs(path) {
		dir := os.Getenv("CREDENTIALS_DIRECTORY")
		if dir == "" {
			return "", false, fmt.Errorf("%s: api_key_file %q is relative and $CREDENTIALS_DIRECTORY is unset", c.file.path(), path)
		}
		path = filepath.Join(dir, path)
	}
	return (&auth.File{Path: path, Required: true}).TryResolve()
}

func (*configuredKeyFile) Invalidate(string) error { return nil }

func storedKey(pf *providerAuthFile) []auth.CredentialStrategy {
	return []auth.CredentialStrategy{
		&auth.ConfigValue{Get: func() string {
			pa, _ := pf.load()
			if strings.HasPrefix(pa.APIKey, "AGE-ENC[") {
				return ""
			}
			return pa.APIKey
		}},
		&encryptedAPIKey{Hush: strategyHushClient, File: pf},
	}
}

func EnvironmentStrategies(reg *providerPkg.Registration) []auth.CredentialStrategy {
	if reg == nil {
		return nil
	}
	names := reg.CredentialEnvs()
	strategies := make([]auth.CredentialStrategy, 0, len(names))
	for _, name := range names {
		if name != "" {
			strategies = append(strategies, &auth.EnvVar{Name: name})
		}
	}
	return strategies
}

type hushStrategy struct {
	build func(*hush.Client) auth.CredentialStrategy

	mu    sync.Mutex
	inner auth.CredentialStrategy
}

func (s *hushStrategy) get(construct bool) (auth.CredentialStrategy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inner != nil || !construct {
		return s.inner, nil
	}
	c, err := strategyHushClient()
	if err != nil {
		return nil, err
	}
	s.inner = s.build(c)
	return s.inner, nil
}

func (s *hushStrategy) TryResolve() (string, bool, error) {
	inner, err := s.get(true)
	if err != nil {
		return "", false, err
	}
	return inner.TryResolve()
}

func (s *hushStrategy) Invalidate(token string) error {
	inner, _ := s.get(false)
	if inner == nil {
		return nil
	}
	return inner.Invalidate(token)
}

type exchangeResolver struct {
	loaded *config.Loaded
	reg    *providerPkg.Registration
	name   string

	address *addressedSignIn

	mu    sync.Mutex
	oauth *auth.OAuth
}

func (e *exchangeResolver) ready() (*auth.OAuth, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.oauth != nil {
		return e.oauth, nil
	}
	h, err := strategyHush()
	if err != nil {
		return nil, err
	}
	if err := ensureExchangeCredential(e.loaded, h, e.reg, e.name); err != nil {
		return nil, err
	}
	e.oauth = &auth.OAuth{Hush: h.Client(), Name: e.name}
	return e.oauth, nil
}

func (e *exchangeResolver) Resolve() (string, error) {
	o, err := e.ready()
	if err != nil {
		return "", err
	}
	tok, ok, err := o.TryResolve()
	if err != nil {
		return "", err
	}
	if !ok {
		return "", notSignedIn(e.loaded, e.name)
	}
	if err := e.address.check(); err != nil {
		return "", err
	}
	return tok, nil
}

func (e *exchangeResolver) Invalidate(token string) error {
	e.mu.Lock()
	o := e.oauth
	e.mu.Unlock()
	if o == nil {
		return nil
	}
	return o.Invalidate(token)
}

func (e *exchangeResolver) Endpoint() string {
	e.mu.Lock()
	o := e.oauth
	e.mu.Unlock()
	if o == nil {
		return ""
	}
	return o.Endpoint()
}

var exchangeSetupMu sync.Mutex

func ensureExchangeCredential(loaded *config.Loaded, mh *managed.Hush, reg *providerPkg.Registration, name string) error {
	exchangeSetupMu.Lock()
	defer exchangeSetupMu.Unlock()

	h := mh.Client()
	if h == nil || reg == nil || reg.ExchangeGrant == "" {
		return nil
	}
	tokenURL := ""
	if reg.ExchangeURL != nil {
		tokenURL = reg.ExchangeURL(loaded)
	}
	if tokenURL == "" {
		return nil
	}

	if err := EnsureHushGrant(mh, reg.ExchangeGrant); err != nil {
		return err
	}

	names, err := h.OAuthList()
	if err != nil {
		return fmt.Errorf("hush: list credentials: %w", err)
	}
	for _, n := range names {
		if n == name {
			return nil
		}
	}

	durable, source := durableSecretFor(loaded, h, reg, name)
	if durable == "" {
		return nil
	}

	if err := h.OAuthRegister(hush.OAuthRegisterRequest{
		Name:         name,
		TokenURL:     tokenURL,
		Grant:        reg.ExchangeGrant,
		RefreshToken: durable,
	}); err != nil {
		return fmt.Errorf("hush: register %s credential from %s: %w", name, source, err)
	}
	fmt.Fprintf(os.Stderr, "figaro: handed the %s credential (%s) to hush; it owns the session token now\n", name, source)
	return nil
}

func durableSecretFor(loaded *config.Loaded, h *hush.Client, reg *providerPkg.Registration, name string) (secret, source string) {
	for _, env := range reg.CredentialEnvs() {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v, "$" + env
		}
	}
	for _, f := range fileStrategies(&providerAuthFile{loaded: loaded, name: name}) {
		if v, ok, _ := f.TryResolve(); ok {
			return v, "a credential file"
		}
	}

	var pa config.ProviderAuth
	if err := loaded.LoadProviderAuth(name, &pa); err != nil || pa.APIKey == "" {
		return "", ""
	}
	path := loaded.ProviderAuthPath(name)
	if !strings.HasPrefix(pa.APIKey, "AGE-ENC[") {
		return pa.APIKey, path
	}
	dec, err := h.Decrypt(map[string]string{"api_key": pa.APIKey})
	if err != nil {
		return "", ""
	}
	return dec["api_key"], path
}

type revivingResolver struct {
	inner  auth.TokenResolver
	gone   func(error) bool
	revive func() error
}

func (r *revivingResolver) Resolve() (string, error) {
	tok, err := r.resolveHeld()
	if err == nil || !r.gone(err) {
		return tok, err
	}
	if rerr := r.revive(); rerr != nil {
		return "", fmt.Errorf("%w (respawning the hush agent: %v)", err, rerr)
	}
	return r.resolveHeld()
}

func (r *revivingResolver) resolveHeld() (string, error) {
	hushAgentMu.RLock()
	defer hushAgentMu.RUnlock()
	return r.inner.Resolve()
}

func (r *revivingResolver) Invalidate(token string) error {
	err := r.invalidateHeld(token)
	if err == nil || !r.gone(err) {
		return err
	}
	if rerr := r.revive(); rerr != nil {
		return fmt.Errorf("%w (respawning the hush agent: %v)", err, rerr)
	}
	return r.invalidateHeld(token)
}

func (r *revivingResolver) invalidateHeld(token string) error {
	hushAgentMu.RLock()
	defer hushAgentMu.RUnlock()
	return r.inner.Invalidate(token)
}

func (r *revivingResolver) Endpoint() string {
	if c, ok := r.inner.(auth.EndpointCarrier); ok {
		return c.Endpoint()
	}
	return ""
}
