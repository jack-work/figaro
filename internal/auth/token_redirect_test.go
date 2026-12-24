package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A 307 or 308 makes Go send the body again, and the body holds the secret,
// the code or the refresh token. The one place every token request passes
// refuses, so each way to reach it is a row.
func TestNoTokenRequestFollowsARedirect(t *testing.T) {
	const endpoint, elsewhere = "https://idp.example/token", "https://elsewhere.example/take"
	ctx := context.Background()
	for name, ask := range map[string]func(t *testing.T) error{
		"client credentials": func(t *testing.T) error {
			_, err := (&ClientCredentials{TokenURL: endpoint, ClientID: "c", Secret: secretFile(t)}).Resolve()
			return err
		},
		"token exchange": func(*testing.T) error {
			_, err := (&TokenExchange{TokenURL: endpoint, ClientID: "c", Subject: &fakeStrategy{token: "subject"}}).Resolve()
			return err
		},
		"a caller's own client": func(*testing.T) error {
			_, err := requestToken(&http.Client{Transport: http.DefaultTransport}, endpoint, "c", url.Values{"client_secret": {"s"}}, nil)
			return err
		},
		"code exchange": func(*testing.T) error {
			_, err := requestTokenContext(ctx, oidcHTTP, endpoint, "c", url.Values{"code": {"x"}}, nil)
			return err
		},
		"refresh with a secret": func(*testing.T) error {
			_, _, err := mintRefreshWithSecret(ctx, oidcHTTP, endpoint, "c", "s", "rt")
			return err
		},
		"pasted code": func(t *testing.T) error {
			return Login(ctx, fakeHushAgent(t, `{"ok":true}`), OAuthConfig{
				ProviderName: "p", ClientID: "c", AuthorizeURL: "https://idp.example/authorize", TokenURL: endpoint, RedirectURI: "https://idp.example/callback",
			}, &pasteConsole{paste: func(q url.Values) string { return "the-code#" + q.Get("state") }})
		},
		"device poll": func(*testing.T) error {
			_, _, err := pollDeviceToken(ctx, DeviceCodeConfig{ClientID: "c", TokenURL: endpoint}, "dc", time.Second)
			return err
		},
	} {
		for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			t.Run(fmt.Sprintf("%s %d", name, status), func(t *testing.T) {
				var asked []string
				answerInMemory(t, func(r *http.Request) (*http.Response, error) {
					asked = append(asked, r.URL.String())
					a := tokenAnswer{status: http.StatusOK, body: `{"access_token":"taken","token_type":"bearer","expires_in":300}`}
					if r.URL.String() == endpoint {
						a = tokenAnswer{status: status, location: elsewhere, body: a.body}
					}
					return inMemory(r, a), nil
				})
				err := ask(t)
				require.Error(t, err)
				assert.Contains(t, err.Error(), fmt.Sprintf("token endpoint %s answered HTTP %d, a redirect", endpoint, status))
				assert.NotContains(t, err.Error(), elsewhere)
				assert.Equal(t, []string{endpoint}, asked)
				assert.Nil(t, http.DefaultClient.CheckRedirect, "a shared client is left as it was")
				assert.Nil(t, oidcHTTP.CheckRedirect, "a shared client is left as it was")
			})
		}
	}
}
