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

const publicEdgePolicy = `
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
principals = ["user:public@auth.kelliher.info"]
`

// publicEdge stands up a web endpoint behind an edge, and a form the policy
// lends the edge's public identity read and listen on.
func publicEdge(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
	require.NoError(t, os.WriteFile(dir+"/outfits/mock.toml", []byte("[system]\nprovider = \"mock\"\nmodel = \"mock-model\"\n"), 0o600))
	policy := filepath.Join(dir, "policy.toml")
	text := strings.ReplaceAll(publicEdgePolicy, "UID", strconv.Itoa(os.Getuid()))
	require.NoError(t, os.WriteFile(policy, []byte(strings.ReplaceAll(text, "TREE", neverForm)), 0o600))
	require.NoError(t, os.WriteFile(dir+"/config.toml", []byte(`default_outfit = "mock"
[authz]
policy = "`+policy+`"
[authz.upstream]
issuer = "https://auth.kelliher.info"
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

func TestAnEdgeStampedPublicUserReadsAndListensToItsForm(t *testing.T) {
	path, tree := publicEdge(t)

	public, _, err := forge(t, path, http.Header{"Remote-User": {"public"}})
	require.NoError(t, err)
	var hello rpc.HelloResponse
	r := public.call(rpc.MethodHello, rpc.HelloRequest{Version: rpc.ProtocolVersion})
	require.Nil(t, r.Error)
	require.NoError(t, json.Unmarshal(r.Result, &hello))
	require.Equal(t, rpc.Principal{Kind: rpc.PrincipalUser, ID: "public@auth.kelliher.info"}, hello.Principal)

	r = public.call(rpc.MethodForm, onAria(tree, nil))
	require.Nil(t, r.Error)
	require.Contains(t, string(r.Result), "a tree")
	r = public.call(rpc.MethodFollow, onAria(tree, nil))
	require.Nil(t, r.Error)

	owner, _, err := forge(t, path, http.Header{"Remote-User": {"admin"}})
	require.NoError(t, err)
	r = owner.call(rpc.MethodSet, onAria(tree, map[string]any{"patch": namePatch("a grown tree")}))
	require.Nil(t, r.Error)

	d, ok := public.delta(5 * time.Second)
	require.True(t, ok, "no form.delta reached the public listener")
	raw, err := json.Marshal(d.Patch)
	require.NoError(t, err)
	require.Contains(t, string(raw), "a grown tree")

	r = public.call(rpc.MethodSet, onAria(tree, map[string]any{"patch": namePatch("defaced")}))
	require.NotNil(t, r.Error)
	require.Equal(t, "figaro.set: user:public@auth.kelliher.info may not set on aria:"+tree, r.Error.Message)

	r = public.call(rpc.MethodForm, onAria(rpc.TroupeFormID, nil))
	require.NotNil(t, r.Error)
	require.Equal(t, "figaro.form: aria "+rpc.TroupeFormID+" not found", r.Error.Message)
	r = public.call(rpc.MethodForm, onAria(rpc.AriasFormID, nil))
	require.Nil(t, r.Error)
	require.Contains(t, string(r.Result), tree)
}

func TestAnUpgradeNamingNoCallerIsRefused(t *testing.T) {
	path, _ := publicEdge(t)
	_, resp, err := forge(t, path, http.Header{})
	require.Error(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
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
