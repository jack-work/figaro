package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const liveNode = `default_outfit = "mock"
[telemetry]
otlp_endpoint = "http://127.0.0.1:4380"
dir = "/home/node/.local/state/figaro"
node_label = "spain-west"
[cli]
troupe = "kelliher"
[troupe]
name = "kelliher"
provider = "figaro"
[endpoint.tls]
listen = "100.64.0.1:7443"
[endpoint.web]
path = "/run/figaro/web.sock"
authn = "upstream"
[authz.upstream]
issuer = "https://auth.test"
[sandbox.boxes.judge]
exec = "/run/figaro/judge.sock"
endpoint = "/run/figaro/judge-endpoint.sock"
[peers.b2c1d7a0-0000-4000-8000-000000000002]
endpoint = "tls://10.77.0.2:7443"
identity = "spiffe://kelliher/node/b2c1d7a0-0000-4000-8000-000000000002"
ca = "ca.crt"
cert = "node.crt"
key = "node.key"
`

// A dev shell that reads the live node's config must not start a second
// copy of the node: detached, the daemon sees no troupe, no node endpoint, no
// web or box endpoint socket of the live node's, no static peers, and no
// troupes/ to dial through. Everything else in the config still applies.
func TestADetachedConfigIsNotTheNode(t *testing.T) {
	t.Setenv(DetachedEnv, "1")
	l, err := loadWith(t, liveNode)
	require.NoError(t, err)
	require.True(t, l.Detached)
	require.Equal(t, "mock", l.Config.DefaultOutfit)
	name, err := l.TroupeName()
	require.NoError(t, err)
	require.Empty(t, name)
	require.Empty(t, l.Config.CLI.Troupe)
	_, tls, err := l.TLSEndpoint()
	require.NoError(t, err)
	require.False(t, tls, "the node endpoint")
	_, web, err := l.WebEndpoint()
	require.NoError(t, err)
	require.False(t, web, "the web endpoint")
	require.Empty(t, l.BoxEndpoints(), "a box endpoint")
	box, ok := l.Box("judge")
	require.True(t, ok, "the box itself stays: an outfit may still run in it")
	require.Equal(t, "/run/figaro/judge.sock", box.Exec)
	require.Empty(t, l.Config.Peers)
	require.Empty(t, l.TroupesDir())
	require.Empty(t, l.TelemetryOTLPEndpoint(), "the live node's collector")
	require.Empty(t, l.Config.Telemetry.Dir, "the live node's telemetry files")
	require.Equal(t, "detached-node", l.TelemetryNodeLabel("detached-node"), "the live node's label")
}

func TestWithoutTheEnvTheConfigIsTheNode(t *testing.T) {
	t.Setenv(DetachedEnv, "")
	l, err := loadWith(t, liveNode)
	require.NoError(t, err)
	require.False(t, l.Detached)
	name, _ := l.TroupeName()
	require.Equal(t, "kelliher", name)
	_, tls, err := l.TLSEndpoint()
	require.NoError(t, err)
	require.True(t, tls)
	require.NotEmpty(t, l.BoxEndpoints())
	require.NotEmpty(t, l.TroupesDir())
	require.Equal(t, "http://127.0.0.1:4380", l.TelemetryOTLPEndpoint())
	require.Equal(t, "spain-west", l.TelemetryNodeLabel("fallback-node"))
}

func TestTelemetryNodeLabelFallbackAndValidation(t *testing.T) {
	t.Setenv(DetachedEnv, "")
	l, err := loadWith(t, "default_outfit = \"mock\"\n")
	require.NoError(t, err)
	require.Equal(t, "store-node-uuid", l.TelemetryNodeLabel("store-node-uuid"))

	_, err = loadWith(t, "[telemetry]\nnode_label = \"bad\\r\\nInjected: 1\"\n")
	require.ErrorContains(t, err, "node_label")
}

// Dev runs exported pager latency into the live figscope and spoiled its
// release comparisons. FIGARO_OTLP_ENDPOINT overrides the config: off (or
// empty) exports nothing, anything else is the endpoint.
func TestTheOTLPEnvOverridesTheConfig(t *testing.T) {
	t.Setenv(DetachedEnv, "")
	l, err := loadWith(t, liveNode)
	require.NoError(t, err)
	for env, want := range map[string]string{"off": "", "": "", "http://10.0.0.9:4318": "http://10.0.0.9:4318"} {
		t.Setenv(OTLPEndpointEnv, env)
		require.Equal(t, want, l.TelemetryOTLPEndpoint(), "FIGARO_OTLP_ENDPOINT=%q", env)
	}
}
