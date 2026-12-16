package sdk

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
)

// Every connection says hello 2 first, without waiting for the answer, so a
// 0.104 daemon never takes it for a 0.103 client. A 0.103 daemon refuses
// that hello; the connection stays up and its status says protocol 1 with no
// protocols, which the CLI names.
func TestAConnectionSaysHelloTwoFirstAndSurvivesItsRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		dial func(transport.Endpoint) (func() error, error)
	}{
		{"the angelus", func(ep transport.Endpoint) (func() error, error) {
			c, err := DialAngelus(ep)
			if err != nil {
				return nil, err
			}
			st, err := c.Status(t.Context())
			if err == nil && (st.Protocol != rpc.Protocol1 || len(st.Protocols) != 0) {
				t.Errorf("status %+v", st)
			}
			return c.Close, err
		}},
		{"an aria", func(ep transport.Endpoint) (func() error, error) {
			c, err := DialAria(Addr{Endpoint: ep, ID: "abcd1234"}, nil)
			if err != nil {
				return nil, err
			}
			return c.Close, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.sock")
			seen := oldDaemon(t, path)
			closeFn, err := tc.dial(transport.UnixEndpoint(path))
			require.NoError(t, err, "a refused hello does not fail the dial")
			defer closeFn()
			select {
			case first := <-seen:
				require.JSONEq(t, `{"version":2}`, trimMethod(t, first, rpc.MethodHello))
			case <-time.After(5 * time.Second):
				t.Fatal("the connection said nothing: no hello 2 first")
			}
		})
	}
}

func oldDaemon(t *testing.T, path string) chan string {
	t.Helper()
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	seen := make(chan string, 4)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			seen <- req.Method + " " + string(req.Params)
			var out []byte
			if req.Method == rpc.MethodHello {
				out, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "protocol version 2; this node speaks 1"}})
			} else {
				out, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": rpc.StatusResponse{Protocol: rpc.Protocol1}})
			}
			conn.Write(append(out, '\n'))
		}
	}()
	return seen
}

func trimMethod(t *testing.T, got, method string) string {
	t.Helper()
	require.Greater(t, len(got), len(method), got)
	require.Equal(t, method, got[:len(method)], "the first call is %q", got)
	return got[len(method)+1:]
}
