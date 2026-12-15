package angelus_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
)

const anonymousEdgePolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.guest]
permissions = ["read:owner:self"]

[roles.tree-public]
permissions = ["read:aria:TREE", "listen:aria:TREE"]

[[bind]]
role = "owner"
principals = ["user:UID", "user:admin@auth.kelliher.info"]

[[bind]]
role = "guest"
principals = ["user:ana@auth.kelliher.info"]

[[bind]]
role = "tree-public"
principals = ["anonymous:public"]
`

// anonymousEdge stands up a web endpoint with [authz.upstream] anonymous as
// given, and a form the policy lends anonymous read and listen on.
func anonymousEdge(t *testing.T, anonymous bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
	require.NoError(t, os.WriteFile(dir+"/outfits/mock.toml", []byte("[system]\nprovider = \"mock\"\nmodel = \"mock-model\"\n"), 0o600))
	policy := filepath.Join(dir, "policy.toml")
	text := strings.ReplaceAll(anonymousEdgePolicy, "UID", strconv.Itoa(os.Getuid()))
	require.NoError(t, os.WriteFile(policy, []byte(strings.ReplaceAll(text, "TREE", neverForm)), 0o600))
	require.NoError(t, os.WriteFile(dir+"/config.toml", []byte(`default_outfit = "mock"
[authz]
policy = "`+policy+`"
[authz.upstream]
issuer = "https://auth.kelliher.info"
anonymous = `+strconv.FormatBool(anonymous)+`
`), 0o600))
	a, acli, ctx := daemonOnStore(t, dir, nil)
	made, err := acli.FormCreate(ctx, "", nil, namePatch("a tree"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(policy, []byte(strings.ReplaceAll(text, "TREE", made.FormID)), 0o600))
	require.NoError(t, a.Policies.Reload(policy))

	loaded, err := config.Load(dir)
	require.NoError(t, err)
	path := filepath.Join(filepath.Dir(a.SocketPath), "web.sock")
	u, err := authz.NewUpstream(loaded.Config.Authz.Upstream, path, a.SocketPath, nil)
	require.NoError(t, err)
	ln, err := angelus.ListenUnix(path, 0o660)
	require.NoError(t, err)
	go a.ServeWeb(ctx, ln, angelus.Web{Admit: u.AdmitRequest})
	return path, made.FormID
}

func (e *edgeClient) delta(wait time.Duration) (rpc.FormDelta, bool) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for {
		_, msg, err := e.c.Read(ctx)
		if err != nil {
			return rpc.FormDelta{}, false
		}
		var m struct {
			Method string        `json:"method"`
			Params rpc.FormDelta `json:"params"`
		}
		if json.Unmarshal(msg, &m) == nil && m.Method == rpc.MethodFormDelta {
			return m.Params, true
		}
	}
}

func TestAnAnonymousUpgradeReadsAndListensToItsForm(t *testing.T) {
	path, tree := anonymousEdge(t, true)

	anon, _, err := forge(t, path, http.Header{})
	require.NoError(t, err)
	var hello rpc.HelloResponse
	r := anon.call(rpc.MethodHello, rpc.HelloRequest{Version: rpc.ProtocolVersion})
	require.Nil(t, r.Error)
	require.NoError(t, json.Unmarshal(r.Result, &hello))
	require.Equal(t, rpc.Principal{Kind: "anonymous", ID: "public"}, hello.Principal)

	r = anon.call(rpc.MethodForm, onAria(tree, nil))
	require.Nil(t, r.Error)
	require.Contains(t, string(r.Result), "a tree")
	r = anon.call(rpc.MethodFollow, onAria(tree, nil))
	require.Nil(t, r.Error)

	owner, _, err := forge(t, path, http.Header{"Remote-User": {"admin"}})
	require.NoError(t, err)
	r = owner.call(rpc.MethodSet, onAria(tree, map[string]any{"patch": namePatch("a grown tree")}))
	require.Nil(t, r.Error)

	d, ok := anon.delta(5 * time.Second)
	require.True(t, ok, "no form.delta reached the anonymous listener")
	raw, err := json.Marshal(d.Patch)
	require.NoError(t, err)
	require.Contains(t, string(raw), "a grown tree")

	r = anon.call(rpc.MethodSet, onAria(tree, map[string]any{"patch": namePatch("defaced")}))
	require.NotNil(t, r.Error)
	require.Equal(t, "figaro.set: anonymous:public may not set on aria:"+tree, r.Error.Message)
}

func TestAnUpgradeNamingACallerIsNeverAnonymous(t *testing.T) {
	path, _ := anonymousEdge(t, true)
	guest, _, err := forge(t, path, http.Header{"Remote-User": {"ana"}})
	require.NoError(t, err)
	var hello rpc.HelloResponse
	r := guest.call(rpc.MethodHello, rpc.HelloRequest{Version: rpc.ProtocolVersion})
	require.Nil(t, r.Error)
	require.NoError(t, json.Unmarshal(r.Result, &hello))
	require.Equal(t, rpc.Principal{Kind: rpc.PrincipalUser, ID: "ana@auth.kelliher.info"}, hello.Principal)

	for name, h := range map[string]http.Header{
		"an unbound user":        {"Remote-User": {"mallory"}},
		"a user named anonymous": {"Remote-User": {"anonymous"}},
	} {
		_, resp, err := forge(t, path, h)
		require.Error(t, err, name)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, name)
	}
	for name, h := range map[string]http.Header{
		"groups and no user":   {"Remote-Groups": {"admins"}},
		"a bearer and no user": {"Authorization": {"Bearer x.y.z"}},
		"a delegation":         {authz.DelegateHeader: {"user:admin@auth.kelliher.info"}},
	} {
		_, resp, err := forge(t, path, h)
		require.Error(t, err, name)
		require.NotEqual(t, http.StatusSwitchingProtocols, resp.StatusCode, name)
	}
}

func TestWithAnonymousOffAnUpgradeNamingNoCallerIsRefusedAsBefore(t *testing.T) {
	path, _ := anonymousEdge(t, false)
	_, resp, err := forge(t, path, http.Header{})
	require.Error(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}
