package angelus

import (
	"context"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/jkrpc"
)

func (a *Angelus) AnswersStatus(ctx context.Context) error {
	conn, err := transport.Dial(transport.UnixEndpoint(a.SocketPath))
	if err != nil {
		return err
	}
	cli := jkrpc.NewClient(conn, nil)
	defer cli.Close()
	var resp rpc.StatusResponse
	return cli.Call(ctx, rpc.MethodStatus, rpc.StatusRequest{SkipMem: true}, &resp)
}
