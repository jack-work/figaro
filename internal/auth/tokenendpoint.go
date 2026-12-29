package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const tokenSkew = 60 * time.Second

type tokenCache struct {
	mu      sync.Mutex
	token   string
	renew   time.Time
	expires time.Time
}

func (c *tokenCache) resolve(now time.Time, mint func() (string, time.Duration, error)) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && now.Before(c.renew) {
		return c.token, nil
	}
	tok, ttl, err := mint()
	if err != nil {
		if coolingDown(err) && c.token != "" && now.Before(c.expires) {
			return c.token, nil
		}
		return "", err
	}
	c.token, c.renew, c.expires = tok, now.Add(ttl-min(tokenSkew, ttl/2)), now.Add(ttl)
	return tok, nil
}

func (c *tokenCache) invalidate(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token, c.renew, c.expires = "", time.Time{}, time.Time{}
	}
}

func nowOr(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}

func httpOr(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return oidcHTTP
}

func discover(client *http.Client, issuer string) (oidcConfiguration, *url.URL, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	iu, err := issuerURL(issuer)
	if err != nil {
		return oidcConfiguration{}, nil, err
	}
	doc := issuer + "/.well-known/openid-configuration"
	var oc oidcConfiguration
	if err := getJSONWith(client, doc, &oc); err != nil {
		return oidcConfiguration{}, nil, fmt.Errorf("oidc discovery: %w", err)
	}
	if strings.TrimRight(oc.Issuer, "/") != issuer {
		return oidcConfiguration{}, nil, fmt.Errorf("%s names issuer %q, configured %q", doc, oc.Issuer, issuer)
	}
	if err := validateOAuthEndpoint(oc.TokenEndpoint, iu, false); err != nil {
		return oidcConfiguration{}, nil, fmt.Errorf("token endpoint: %w", err)
	}
	return oc, iu, nil
}

type tokenResponse struct {
	IDToken      string
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
}

func (t tokenResponse) lifetime() time.Duration { return time.Duration(t.ExpiresIn) * time.Second }

func requestToken(client *http.Client, endpoint, clientID string, form url.Values, authorize func(*http.Request)) (tokenResponse, error) {
	return requestTokenContext(context.Background(), client, endpoint, clientID, form, authorize)
}

func requestTokenContext(ctx context.Context, client *http.Client, endpoint, clientID string, form url.Values, authorize func(*http.Request)) (tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	if authorize != nil {
		authorize(req)
	}
	asked := requestKey(endpoint, form, req.Header.Get("Authorization"))
	if err := refusedTokens.held(asked, time.Now()); err != nil {
		return tokenResponse{}, fmt.Errorf("client %s: %w", clientID, err)
	}
	resp, err := tokenEndpoints.do(client, req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("client %s: token request: %w", clientID, err)
	}
	refusedTokens.answered(asked, resp.StatusCode, time.Now())
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tokenResponse{}, err
	}
	var out struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
	}
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK {
		return tokenResponse{}, fmt.Errorf("client %s: token endpoint: HTTP %d", clientID, resp.StatusCode)
	}
	if out.AccessToken == "" {
		return tokenResponse{}, fmt.Errorf("client %s: token endpoint returned no access_token", clientID)
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer") {
		return tokenResponse{}, fmt.Errorf("client %s: token endpoint returned an unsupported token type", clientID)
	}
	return tokenResponse{IDToken: out.IDToken, AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, ExpiresIn: out.ExpiresIn}, nil
}
