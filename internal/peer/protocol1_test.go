package peer_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/jkrpc"
)

// oldNode answers a passage as a node of the given protocol would (0: a
// 0.103 node, which names none) and records what each method was sent.
func oldNode(t *testing.T, p *peertest.PKI, protocol int) (string, chan string) {
	t.Helper()
	tlsCfg, err := peer.ServerTLS(p.Endpoint("b", ""), nil)
	require.NoError(t, err)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ln := tls.NewListener(raw, tlsCfg)
	t.Cleanup(func() { ln.Close() })
	got := make(chan string, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				r := bufio.NewReader(conn)
				if _, err := r.ReadBytes('\n'); err != nil {
					conn.Close()
					return
				}
				answer, _ := json.Marshal(rpc.PassageAnswer{Protocol: protocol})
				conn.Write(append(answer, '\n'))
				record := func(_ context.Context, params json.RawMessage) (any, error) {
					got <- string(params)
					return map[string]any{}, nil
				}
				jkrpc.NewServer(jkrpc.NewConn(conn), map[string]jkrpc.HandlerFunc{
					rpc.MethodTroupeEntries: record,
					rpc.MethodTroupeSign:    record,
				}).Serve(context.Background())
			}()
		}
	}()
	return raw.Addr().String(), got
}

// Until 0.105.0 a node writes the address under the old key to a peer whose
// passage answer names no protocol, and under endpoint to one that names 2.
func TestALinkWritesTheAddressKeyItsPeerReads(t *testing.T) {
	for _, tc := range []struct {
		protocol    int
		key, absent string
	}{
		{0, `"door":"a.lan:7443"`, `"endpoint"`},
		{rpc.ProtocolVersion, `"endpoint":"a.lan:7443"`, `"door"`},
	} {
		p := peertest.NewPKI(t, "fed")
		addr, got := oldNode(t, p, tc.protocol)
		a := &peer.Dialer{Members: members(t, p.Peer("a", "b", addr))}
		l, err := a.Open(context.Background(), "b", rpc.Passage{}, nil)
		require.NoError(t, err)
		_, err = l.TroupeEntries(context.Background(), rpc.TroupeEntriesRequest{Troupe: "t", Entries: []json.RawMessage{json.RawMessage(`{"kind":"join","endpoint":"a.lan:7443"}`)}})
		require.NoError(t, err)
		sent := <-got
		require.Contains(t, sent, tc.key, "protocol %d", tc.protocol)
		require.NotContains(t, sent, tc.absent, "protocol %d", tc.protocol)
		_, err = l.TroupeSign(context.Background(), rpc.TroupeSignRequest{Troupe: "t", Node: "n", Endpoint: "a.lan:7443"})
		require.NoError(t, err)
		sent = <-got
		require.Contains(t, sent, tc.key, "protocol %d", tc.protocol)
		require.NotContains(t, sent, tc.absent, "protocol %d", tc.protocol)
		l.Close()
	}
}

// A 0.103 node's passage names no protocol; the connection it opens is
// served as protocol 1 until 0.105.0.
func TestAPassageWithoutAProtocolIsServedAsProtocol1(t *testing.T) {
	for _, tc := range []struct {
		passage string
		want    int
	}{
		{`{}`, rpc.Protocol1},
		{`{"protocol":2}`, rpc.ProtocolVersion},
	} {
		p := peertest.NewPKI(t, "fed")
		tlsCfg, err := peer.ServerTLS(p.Endpoint("b", ""), nil)
		require.NoError(t, err)
		raw, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		ln := tls.NewListener(raw, tlsCfg)
		d := &peer.Endpoint{Members: members(t, p.Peer("b", "a", "127.0.0.1:1"))}
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			ctx, err := d.Admit(context.Background(), conn)
			if err != nil {
				conn.Close()
				return
			}
			jkrpc.NewServer(jkrpc.NewConn(conn), map[string]jkrpc.HandlerFunc{
				"protocol": func(ctx context.Context, _ json.RawMessage) (any, error) { return rpc.ConnProtocol(ctx), nil },
			}).Serve(ctx)
		}()
		cfgA := p.Peer("a", "b", raw.Addr().String())
		cert, err := tls.LoadX509KeyPair(cfgA.Cert, cfgA.Key)
		require.NoError(t, err)
		conn, err := tls.Dial("tcp", raw.Addr().String(), &tls.Config{Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true})
		require.NoError(t, err)
		_, err = conn.Write([]byte(tc.passage + "\n"))
		require.NoError(t, err)
		r := bufio.NewReader(conn)
		line, err := r.ReadBytes('\n')
		require.NoError(t, err)
		var answer rpc.PassageAnswer
		require.NoError(t, json.Unmarshal(line, &answer))
		require.Equal(t, rpc.ProtocolVersion, answer.Protocol, "the answer names this node's protocol, so a 0.104 dialer does not take it for a 0.103 node")
		cli := jkrpc.NewClient(jkrpc.NewConn(bufferedConn{r, conn}), nil)
		var got int
		require.NoError(t, cli.Call(context.Background(), "protocol", nil, &got))
		require.Equal(t, tc.want, got, "passage %s", tc.passage)
		cli.Close()
		ln.Close()
	}
}

type bufferedConn struct {
	r *bufio.Reader
	net.Conn
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
