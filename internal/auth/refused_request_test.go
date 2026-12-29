package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestARefusedCredentialIsNotSentAgainUntilItChanges(t *testing.T) {
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		_ = r.ParseForm()
		if r.Form.Get("client_secret") != "right" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"t","token_type":"bearer","expires_in":60}`))
	}))
	defer srv.Close()
	send := func(secret string) error {
		_, err := requestToken(srv.Client(), srv.URL+"/refused-credential", "c", url.Values{"client_secret": {secret}}, nil)
		return err
	}
	require.ErrorContains(t, send("wrong"), "HTTP 401")
	require.ErrorContains(t, send("wrong"), "not sent again before")
	require.Equal(t, 1, asked)
	require.NoError(t, send("right"))
	require.NoError(t, send("right"))
	require.Equal(t, 3, asked)
}

func TestTheHoldOfARefusedCredentialGrowsAndEnds(t *testing.T) {
	r := &refusedRequests{byKey: map[[32]byte]refusedRequest{}}
	key := requestKey("https://idp/token", nil, "")
	now := time.Unix(1_766_000_000, 0)
	for _, hold := range []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 8 * time.Hour} {
		require.NoError(t, r.held(key, now))
		r.answered(key, http.StatusBadRequest, now)
		require.Error(t, r.held(key, now.Add(hold-time.Second)))
		now = now.Add(hold)
	}
	r.answered(key, http.StatusBadGateway, now)
	require.NoError(t, r.held(key, now))
	r.answered(key, http.StatusOK, now)
	require.Empty(t, r.byKey)
}
