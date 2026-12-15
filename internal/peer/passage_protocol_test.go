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

// A node answering a passage as one of another protocol would is refused by
// the dialer before any call; until 0.105.0 that excludes figaro 0.103,
// which names none.
func TestADialerRefusesANodeOfAnotherProtocol(t *testing.T) {
	for _, tc := range []struct {
		protocol int
		refused  bool
	}{
		{0, false},
		{rpc.ProtocolVersion + 1, true},
		{rpc.ProtocolVersion, false},
	} {
		p := peertest.NewPKI(t, "fed")
		tlsCfg, err := peer.ServerTLS(p.Endpoint("b", ""), nil)
		require.NoError(t, err)
		raw, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		ln := tls.NewListener(raw, tlsCfg)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if _, err := bufio.NewReader(conn).ReadBytes('\n'); err != nil {
				conn.Close()
				return
			}
			answer, _ := json.Marshal(rpc.PassageAnswer{Protocol: tc.protocol})
			conn.Write(append(answer, '\n'))
			jkrpc.NewServer(jkrpc.NewConn(conn), map[string]jkrpc.HandlerFunc{}).Serve(context.Background())
		}()
		a := &peer.Dialer{Members: members(t, p.Peer("a", "b", raw.Addr().String()))}
		l, err := a.Open(context.Background(), "b", rpc.Passage{}, nil)
		if tc.refused {
			var refused *peer.Refused
			require.ErrorAs(t, err, &refused, "protocol %d", tc.protocol)
			require.Contains(t, refused.Reason, "protocol", "protocol %d", tc.protocol)
		} else {
			require.NoError(t, err)
			l.Close()
		}
		ln.Close()
	}
}

// A passage naming another protocol is answered with an error the other
// node reads as a refusal, and the connection serves nothing; until 0.105.0
// one naming none (figaro 0.103) or 1 is served.
func TestAnEndpointRefusesAPassageOfAnotherProtocol(t *testing.T) {
	for _, tc := range []struct {
		passage string
		refused bool
	}{
		{`{}`, false},
		{`{"protocol":1}`, false},
		{`{"protocol":3}`, true},
		{`{"protocol":2}`, false},
	} {
		p := peertest.NewPKI(t, "fed")
		tlsCfg, err := peer.ServerTLS(p.Endpoint("b", ""), nil)
		require.NoError(t, err)
		raw, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		ln := tls.NewListener(raw, tlsCfg)
		d := &peer.Endpoint{Members: members(t, p.Peer("b", "a", "127.0.0.1:1"))}
		admitted := make(chan error, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, err = d.Admit(context.Background(), conn)
			admitted <- err
			conn.Close()
		}()
		cfgA := p.Peer("a", "b", raw.Addr().String())
		cert, err := tls.LoadX509KeyPair(cfgA.Cert, cfgA.Key)
		require.NoError(t, err)
		conn, err := tls.Dial("tcp", raw.Addr().String(), &tls.Config{Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true})
		require.NoError(t, err)
		_, err = conn.Write([]byte(tc.passage + "\n"))
		require.NoError(t, err)
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		require.NoError(t, err)
		var answer rpc.PassageAnswer
		require.NoError(t, json.Unmarshal(line, &answer))
		require.Equal(t, rpc.ProtocolVersion, answer.Protocol)
		if tc.refused {
			require.Contains(t, answer.Error, "protocol", "passage %s", tc.passage)
			require.Error(t, <-admitted)
		} else {
			require.Empty(t, answer.Error)
			require.NoError(t, <-admitted)
		}
		conn.Close()
		ln.Close()
	}
}
