package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pasteConsole struct {
	quiet
	mu    sync.Mutex
	link  string
	paste func(authorize url.Values) string
}

func (p *pasteConsole) Link(u string) {
	p.mu.Lock()
	p.link = u
	p.mu.Unlock()
}

func (p *pasteConsole) AskSecret(context.Context, string) ([]byte, error) {
	p.mu.Lock()
	link := p.link
	p.mu.Unlock()
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	return []byte(p.paste(u.Query())), nil
}

type fakeTokenEndpoint struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits []map[string]string
}

func newFakeTokenEndpoint(t *testing.T) *fakeTokenEndpoint {
	t.Helper()
	f := &fakeTokenEndpoint{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.hits = append(f.hits, body)
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "refresh_token": "rt", "expires_in": 3600})
	}))
	t.Cleanup(f.srv.Close)
	prev := oidcHTTP
	oidcHTTP = f.srv.Client()
	t.Cleanup(func() { oidcHTTP = prev })
	return f
}

func (f *fakeTokenEndpoint) exchanges() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.hits...)
}

func (f *fakeTokenEndpoint) config() OAuthConfig {
	return OAuthConfig{
		ProviderName: "anthropic-test",
		AuthorizeURL: "https://idp.invalid/oauth/authorize",
		TokenURL:     f.srv.URL + "/v1/oauth/token",
		RedirectURI:  "https://idp.invalid/oauth/code/callback",
		ClientID:     "client",
		Scopes:       "user:inference",
	}
}

func runLogin(t *testing.T, paste func(url.Values) string) (*fakeTokenEndpoint, url.Values, error) {
	t.Helper()
	t.Setenv("BROWSER", "true")
	f := newFakeTokenEndpoint(t)
	var seen url.Values
	c := &pasteConsole{paste: func(q url.Values) string { seen = q; return paste(q) }}
	err := Login(context.Background(), fakeHushAgent(t, `{"ok":true}`), f.config(), c)
	return f, seen, err
}

// The verifier must stay in the back channel: an authorize URL that carries it
// as state hands it to anyone who sees the code.
func TestLoginAuthorizeStateIsNotTheVerifier(t *testing.T) {
	f, q, err := runLogin(t, func(q url.Values) string { return "the-code#" + q.Get("state") })
	require.NoError(t, err)
	require.Len(t, f.exchanges(), 1)
	verifier := f.exchanges()[0]["code_verifier"]
	require.NotEmpty(t, verifier)
	state := q.Get("state")
	assert.NotEqual(t, verifier, state)
	assert.NotContains(t, q.Encode(), verifier)
	assert.GreaterOrEqual(t, len(state), 43, "32 random bytes, base64url")
}

func TestLoginHappyPathSendsStateAndVerifier(t *testing.T) {
	f, q, err := runLogin(t, func(q url.Values) string { return "  the-code#" + q.Get("state") + "\n" })
	require.NoError(t, err)
	require.Len(t, f.exchanges(), 1)
	got := f.exchanges()[0]
	assert.Equal(t, "the-code", got["code"])
	assert.Equal(t, q.Get("state"), got["state"])
	assert.NotEmpty(t, got["code_verifier"])
	assert.Equal(t, "authorization_code", got["grant_type"])
}

func TestLoginRefusesWrongOrMissingStateWithoutExchange(t *testing.T) {
	for name, paste := range map[string]func(url.Values) string{
		"missing":   func(url.Values) string { return "the-code" },
		"empty":     func(url.Values) string { return "the-code#" },
		"wrong":     func(url.Values) string { return "the-code#not-ours" },
		"truncated": func(q url.Values) string { s := q.Get("state"); return "the-code#" + s[:len(s)-1] },
		"extended":  func(q url.Values) string { return "the-code#" + q.Get("state") + "x" },
	} {
		t.Run(name, func(t *testing.T) {
			f, _, err := runLogin(t, paste)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "state")
			assert.Empty(t, f.exchanges(), "no code may reach the token endpoint")
		})
	}
}
