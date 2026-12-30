package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

type lockedText struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedText) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(b)
}

func (w *lockedText) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// listingDaemon answers its own rows at once and each peer's when that peer
// does: a call for a peer waits on its channel.
func listingDaemon(t *testing.T, own rpc.ListResponse, peers map[string]chan rpc.ListResponse) string {
	t.Helper()
	dir := shortRuntimeDir(t)
	ln, err := net.Listen("unix", filepath.Join(dir, "angelus.sock"))
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	answer := func(m jkrpc.Message) any {
		switch m.Method {
		case rpc.MethodHello:
			return rpc.HelloResponse{Version: rpc.ProtocolVersion, Node: "node-here"}
		case rpc.MethodList:
			var req rpc.ListRequest
			_ = json.Unmarshal(m.Params, &req)
			if ch, ok := peers[req.Node]; ok {
				return <-ch
			}
			return own
		}
		return struct{}{}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conn := jkrpc.NewConn(c)
			go func() {
				for {
					m, err := conn.Recv()
					if err != nil {
						return
					}
					go func() {
						raw, _ := json.Marshal(answer(m))
						_ = conn.Send(jkrpc.Message{JSONRPC: "2.0", ID: m.ID, Result: raw})
					}()
				}
			}()
		}
	}()
	return dir
}

// This machine's rows are on the terminal while a peer is still silent, and
// each peer's rows follow when it answers. ls through a troupe once waited for
// the slowest peer before it printed anything.
func TestLsPrintsThisNodesRowsBeforeASilentPeerAnswers(t *testing.T) {
	const silent, quick = "aaaaaaaa-0000-4000-8000-000000000000", "bbbbbbbb-0000-4000-8000-000000000000"
	row := func(id, mantra string) rpc.FigaroInfoResponse {
		return rpc.FigaroInfoResponse{ID: strings.Repeat(id, 32), Mantra: mantra, Vector: []int{1}, Kind: "conversation", CreatedAt: time.Now().UnixMilli()}
	}
	peers := map[string]chan rpc.ListResponse{silent: make(chan rpc.ListResponse, 1), quick: make(chan rpc.ListResponse, 1)}
	dir := listingDaemon(t, rpc.ListResponse{Figaros: []rpc.FigaroInfoResponse{row("1", "born here")}, Peers: []string{silent, quick}}, peers)
	loaded := isolateColdStart(t, dir)
	out, errs := &lockedText{}, &lockedText{}
	oldOut, oldErr := stdout, stderrw
	stdout, stderrw = out, errs
	t.Cleanup(func() { stdout, stderrw = oldOut, oldErr })
	shows := func(what string) func() bool { return func() bool { return strings.Contains(out.String(), what) } }

	done := make(chan struct{})
	go func() { defer close(done); runList(loaded, lsOpts{limit: 10}) }()
	require.Eventually(t, shows("born here"), 5*time.Second, 5*time.Millisecond, "a silent peer held this node's own rows: %s", errs)
	peers[quick] <- rpc.ListResponse{Figaros: []rpc.FigaroInfoResponse{row("2", "born over there")}}
	require.Eventually(t, shows("born over there"), 5*time.Second, 5*time.Millisecond, "a silent peer held another peer's rows")
	require.Contains(t, out.String(), "bbbbbbbb/", "a peer's row does not say where it is")
	select {
	case <-done:
		t.Fatal("ls ended before the last peer had answered")
	default:
	}
	peers[silent] <- rpc.ListResponse{Unreachable: []rpc.NodeUnreachable{{Node: silent, Error: "no answer"}}}
	<-done
	require.Equal(t, 1, strings.Count(errs.String(), "node "+silent), errs.String())
}
