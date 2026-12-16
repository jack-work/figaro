package angelus

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/figaro/internal/troupe"
	"github.com/jack-work/jkrpc"
)

// Until 0.105.0 a 0.103 client keeps working against this daemon, through a
// box host endpoint as anywhere: one that says hello 1, or none (the 0.103
// CLI never does), is answered and reported as protocol 1 and hears its
// lapse under the old name, so it refollows on a new connection as it always
// did. A 0.104 client says hello 2 first and hears endpoint.lapsed.
func TestAConnectionLapsesUnderTheNameItsHelloSpeaks(t *testing.T) {
	is := peertest.NewIssuer(t)
	var session atomic.Pointer[authz.Session]
	session.Store(openSession(t, is, 2*time.Second))
	path := shortSocketPath(t)
	ln, err := ListenUnix(path, 0o600)
	require.NoError(t, err)
	h := &handlers{angelus: &Angelus{Hubs: newHubs(), Registry: NewRegistry(), Policies: seats(t, session.Load().Principal().String())}}
	h.angelus.Handlers = h.endpoint(map[string]jkrpc.HandlerFunc{rpc.MethodHello: h.hello, rpc.MethodStatus: h.status}, authz.AllowAll())
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	admit := func(ctx context.Context, _ net.Conn) (context.Context, error) {
		return authz.WithSession(ctx, session.Load()), nil
	}
	go h.angelus.Serve(ctx, ln, authz.EndpointHost, admit)

	for _, tc := range []struct {
		hello int
		lapse string
	}{
		{1, "door.lapsed"},
		{1, "door.lapsed"},
		{2, rpc.MethodEndpointLapsed},
		{0, "door.lapsed"},
	} {
		conn, err := net.Dial("unix", path)
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		r := bufio.NewReader(conn)
		if tc.hello != 0 {
			_, err = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{"version":%d}}`+"\n", rpc.MethodHello, tc.hello)
			require.NoError(t, err)
			line, err := r.ReadBytes('\n')
			require.NoError(t, err)
			var resp struct {
				Result rpc.HelloResponse `json:"result"`
			}
			require.NoError(t, json.Unmarshal(line, &resp), "%s", line)
			require.Equal(t, tc.hello, resp.Result.Version, "the hello is answered in the caller's protocol")
		}
		_, err = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":2,"method":%q,"params":{"skip_mem":true}}`+"\n", rpc.MethodStatus)
		require.NoError(t, err)
		line, err := r.ReadBytes('\n')
		require.NoError(t, err)
		var st struct {
			Result rpc.StatusResponse `json:"result"`
		}
		require.NoError(t, json.Unmarshal(line, &st), "%s", line)
		want := tc.hello
		if want == 0 {
			want = rpc.Protocol1
		}
		require.Equal(t, want, st.Result.Protocol, "a 0.103 CLI compares the protocol status reports")
		require.Equal(t, []int{rpc.Protocol1, rpc.ProtocolVersion}, st.Result.Protocols)
		line, err = r.ReadBytes('\n')
		require.NoError(t, err, "the connection ended without saying why")
		var lapsed struct {
			Method string             `json:"method"`
			Params rpc.EndpointLapsed `json:"params"`
		}
		require.NoError(t, json.Unmarshal(line, &lapsed))
		require.Equal(t, tc.lapse, lapsed.Method, "hello %d", tc.hello)
		require.Equal(t, webTokenReason, lapsed.Params.Reason)
		conn.Close()
		session.Store(openSession(t, is, 2*time.Second))
	}
}

func TestAHelloOfAnotherProtocolIsRefused(t *testing.T) {
	h := &handlers{angelus: &Angelus{Hubs: newHubs()}}
	for _, v := range []int{0, 3} {
		_, err := h.hello(rpc.WithConnProtocol(context.Background(), rpc.ProtocolVersion), json.RawMessage(fmt.Sprintf(`{"version":%d}`, v)))
		require.Error(t, err, "version %d", v)
	}
}

// Until 0.105.0 a 0.103 node joins through this one: its sign request names
// the address under the old key, and the entries it is answered with carry
// that key too, so it can verify its own join; gossip to it does the same.
func TestAProtocol1NodeJoinsAndGossips(t *testing.T) {
	r := newSignRig(t, true)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	params, err := json.Marshal(map[string]any{"troupe": "estate", "node": "node-b", "public_key": []byte(pub), "door": "b.lan:7443"})
	require.NoError(t, err)
	ctx := rpc.WithConnProtocol(as("member"), rpc.Protocol1)
	out, err := r.call[rpc.MethodTroupeSign](ctx, params)
	require.NoError(t, err)
	resp := out.(rpc.TroupeSignResponse)
	require.Equal(t, "b.lan:7443", r.a.Peers.(*peer.Ledger).View().Members["node-b"].Endpoint)
	joined := 0
	for _, e := range resp.Entries {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(e, &fields))
		require.NotContains(t, fields, "endpoint")
		if fields["node"] == "node-b" {
			require.Equal(t, "b.lan:7443", fields["door"])
			joined++
		}
	}
	require.Equal(t, 1, joined)
	es, err := troupe.Decode(resp.Entries)
	require.NoError(t, err)
	_, err = troupe.NewLedger("estate", r.root).Merge(es...)
	require.NoError(t, err, "entries written for a protocol 1 node are read back by this one")

	hs := NewHandlers(ServerConfig{Angelus: r.a, Config: &config.Loaded{}, Ctx: context.Background()})
	owner := authz.WithPrincipal(context.Background(), rpc.Principal{Kind: rpc.PrincipalUser, ID: "0"})
	gossip, _ := json.Marshal(rpc.TroupeEntriesRequest{Troupe: "estate", Entries: resp.Entries})
	for _, tc := range []struct {
		protocol    int
		key, absent string
	}{
		{rpc.Protocol1, `"door":"b.lan:7443"`, `"endpoint"`},
		{rpc.ProtocolVersion, `"endpoint":"b.lan:7443"`, `"door"`},
	} {
		out, err := hs.Map[rpc.MethodTroupeEntries](rpc.WithConnProtocol(owner, tc.protocol), gossip)
		require.NoError(t, err)
		var all string
		for _, e := range out.(rpc.TroupeEntriesResponse).Entries {
			all += string(e)
		}
		require.Contains(t, all, tc.key, "gossip to protocol %d", tc.protocol)
		require.NotContains(t, all, tc.absent, "gossip to protocol %d", tc.protocol)
	}
}

// A stopping daemon tells each connection why it closes, in the name that
// connection's protocol knows.
func TestAStopLapsesEachConnectionUnderItsProtocolsName(t *testing.T) {
	for _, tc := range []struct {
		hello int
		lapse string
	}{
		{0, "door.lapsed"},
		{1, "door.lapsed"},
		{2, rpc.MethodEndpointLapsed},
	} {
		path := shortSocketPath(t)
		ln, err := ListenUnix(path, 0o600)
		require.NoError(t, err)
		h := &handlers{angelus: &Angelus{Hubs: newHubs(), Registry: NewRegistry()}}
		h.angelus.Handlers = h.endpoint(map[string]jkrpc.HandlerFunc{rpc.MethodHello: h.hello}, authz.AllowAll())
		ctx, stop := context.WithCancelCause(context.Background())
		go h.angelus.Serve(ctx, ln, authz.EndpointLocal, func(ctx context.Context, _ net.Conn) (context.Context, error) { return ctx, nil })
		conn, err := net.Dial("unix", path)
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		r := bufio.NewReader(conn)
		_, err = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{"version":%d}}`+"\n", rpc.MethodHello, max(tc.hello, 1))
		require.NoError(t, err)
		_, err = r.ReadBytes('\n')
		require.NoError(t, err)
		if tc.hello == 0 {
			conn.Close()
			conn, err = net.Dial("unix", path)
			require.NoError(t, err)
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
			r = bufio.NewReader(conn)
			_, err = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":1,"method":%q}`+"\n", "no.such.method")
			require.NoError(t, err)
			_, err = r.ReadBytes('\n')
			require.NoError(t, err)
		}
		stop(&EndpointShut{Reason: "the daemon is stopping"})
		line, err := r.ReadBytes('\n')
		require.NoError(t, err, "hello %d: the connection ended without saying why", tc.hello)
		var lapsed struct {
			Method string `json:"method"`
		}
		require.NoError(t, json.Unmarshal(line, &lapsed))
		require.Equal(t, tc.lapse, lapsed.Method, "hello %d", tc.hello)
		conn.Close()
	}
}
