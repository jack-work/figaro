package box

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/jkrpc"
)

func TestBoxScopeEndAnswersKilledAndContainedOnTheWire(t *testing.T) {
	if mEnd != "box.scope.end" {
		t.Fatalf("the scope-end method is %q on the wire; older daemons and servers pair box.scope.end with box.session.killscope", mEnd)
	}
	s := serve(t)
	b := open(t, s, "wire-a")
	if _, err := b.Sessions().Start(sandbox.ExecRequest{Command: "sleep 300"}); err != nil {
		t.Fatal(err)
	}
	nc, err := net.Dial("unix", s.sock)
	if err != nil {
		t.Fatal(err)
	}
	c := jkrpc.NewClient(jkrpc.NewConn(nc), nil)
	defer c.Close()
	ctx := context.Background()
	if err := c.Call(ctx, mOpen, openReq{Scope: "wire-a"}, nil); err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	if err := c.Call(ctx, "box.scope.end", struct{}{}, &raw); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["killed"] != float64(1) || got["contained"] != false {
		t.Fatalf("box.scope.end answered %s, want {\"killed\":1,\"contained\":false} from a server with no cgroup whose scope ran", raw)
	}
	var n int
	if err := c.Call(ctx, "box.session.killscope", struct{}{}, &n); err != nil || n != 0 {
		t.Fatalf("the older box.session.killscope still answers a bare count: %d, %v", n, err)
	}
}
