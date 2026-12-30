//go:build !windows

package auth

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/testreap"
	hush "github.com/jack-work/hush/client"
	hushconfig "github.com/jack-work/hush/config"
	"github.com/jack-work/hush/managed"
)

type embeddedVault struct {
	*managed.Hush
	state string
}

func newEmbeddedVault(t *testing.T) *embeddedVault {
	t.Helper()
	root, err := os.MkdirTemp("", "fv")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	dirs := &hushconfig.Dirs{ConfigDir: filepath.Join(root, "c"), StateDir: filepath.Join(root, "s"), RuntimeDir: filepath.Join(root, "r")}
	for _, d := range []string{dirs.ConfigDir, dirs.StateDir, dirs.RuntimeDir} {
		require.NoError(t, os.Mkdir(d, 0o700))
	}
	passphrase := filepath.Join(root, "passphrase")
	require.NoError(t, os.WriteFile(passphrase, []byte("synthetic"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirs.ConfigDir, "hush.toml"), []byte("[unlock]\nmethod = \"file\"\nfile = \""+passphrase+"\"\n"), 0o600))
	h, err := managed.New(managed.Options{
		AppName:  "figaro-refusal-test",
		Mode:     managed.ModeEmbedded,
		Dirs:     dirs,
		AgentEnv: []string{testreap.Scope(t)},
	})
	require.NoError(t, err)
	_, err = h.Init([]byte("synthetic"))
	require.NoError(t, err)
	v := &embeddedVault{Hush: h, state: dirs.StateDir}
	v.wake(t)
	t.Cleanup(func() { v.sleep(t) })
	return v
}

func (v *embeddedVault) wake(t *testing.T) {
	t.Helper()
	require.NoError(t, v.EnsureReady())
}

func (v *embeddedVault) sleep(t *testing.T) {
	t.Helper()
	if v.Client().Ping() != nil {
		return
	}
	require.NoError(t, v.Client().Shutdown())
	require.Eventually(t, func() bool { return v.Client().Ping() != nil }, 5*time.Second, 5*time.Millisecond)
}

func (v *embeddedVault) latch(t *testing.T, name, reason string) {
	t.Helper()
	path := filepath.Join(v.state, "oauth", name+".toml")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("relogin_required = \""+reason+"\"\n"+string(raw)), 0o600))
}

func (v *embeddedVault) endWaits(t *testing.T) {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(v.state, "*cooldown*"))
	require.NoError(t, err)
	require.NotEmpty(t, dirs, "the wait is not on disk")
	for _, d := range dirs {
		require.NoError(t, os.RemoveAll(d))
	}
}

type hushAnswer struct {
	status int
	body   string
}

var (
	hushThrottled = hushAnswer{http.StatusTooManyRequests, `{"error":"temporarily_unavailable","error_description":"Too many requests. Try again later."}`}
	hushRevoked   = hushAnswer{http.StatusBadRequest, `{"error":"invalid_grant"}`}
	hushMinted    = hushAnswer{http.StatusOK, `{"access_token":"A2","refresh_token":"R2","expires_in":3600}`}
)

// Each try is a refresh asked of a freshly started agent, as after the agent's
// own restart, so only what the credential file says carries over.
func TestOnlyARevokedGrantEndsAVaultCredential(t *testing.T) {
	const latchedOnA429 = "token endpoint 429: temporarily_unavailable: Too many requests. Try again later."
	for name, tc := range map[string]struct {
		latched      string
		answers      []hushAnswer
		tries        []string
		waitedBefore int
		posts        int32
	}{
		"a 429 leaves it alive, nobody asks during the wait, and it refreshes afterwards": {
			answers: []hushAnswer{hushThrottled, hushMinted}, tries: []string{"try later", "try later", "A2"}, waitedBefore: 2, posts: 2,
		},
		"a file hush 0.18.5 latched on a 429 loads and refreshes": {
			latched: latchedOnA429, answers: []hushAnswer{hushMinted}, tries: []string{"A2"}, posts: 1,
		},
		"invalid_grant still asks for a sign-in and is not asked again": {
			answers: []hushAnswer{hushRevoked, hushMinted}, tries: []string{"sign in", "sign in"}, posts: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a := tc.answers[min(int(posts.Add(1)), len(tc.answers))-1]
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(a.status)
				io.WriteString(w, a.body)
			}))
			t.Cleanup(srv.Close)
			v := newEmbeddedVault(t)
			require.NoError(t, v.Client().OAuthRegister(hush.OAuthRegisterRequest{
				Name: "rou2", TokenURL: srv.URL, ClientID: "client", AccessToken: "A1", RefreshToken: "R1", ExpiresIn: 3600,
			}))

			for i, want := range tc.tries {
				v.sleep(t)
				if i == 0 && tc.latched != "" {
					v.latch(t, "rou2", tc.latched)
				}
				if i > 0 && i == tc.waitedBefore {
					v.endWaits(t)
				}
				v.wake(t)
				require.Equal(t, want, refreshOutcome(&OAuth{Hush: v.Client(), Name: "rou2", StateDir: t.TempDir()}), "try %d", i)
			}
			require.Equal(t, tc.posts, posts.Load())
			raw, err := os.ReadFile(filepath.Join(v.state, "oauth", "rou2.toml"))
			require.NoError(t, err)
			require.Equal(t, tc.tries[len(tc.tries)-1] == "sign in", strings.Contains(string(raw), "relogin_required"))
		})
	}
}

func refreshOutcome(o *OAuth) string {
	err := o.Invalidate("A1")
	switch {
	case errors.Is(err, ErrLoginRequired):
		return "sign in"
	case err != nil:
		return "try later"
	}
	token, err := o.Resolve()
	if err != nil {
		return err.Error()
	}
	return token
}
