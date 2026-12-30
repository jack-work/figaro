package cli

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/sdk"
)

type nodeRows struct {
	node string
	resp *rpc.ListResponse
	err  error
}

type elsewhere struct {
	asked   int
	answers chan nodeRows
	done    func()
}

func listHere(ctx context.Context, acli *sdk.Angelus, req rpc.ListRequest) (*rpc.ListResponse, *elsewhere, error) {
	home, homeNode := homeBeside(ctx, acli)
	req.Own = true
	if home != nil {
		req.ExceptNodes = append(slices.Clone(req.ExceptNodes), homeNode)
	}
	here, err := acli.ListWith(ctx, req)
	if err != nil {
		if home != nil {
			home.Close()
		}
		return nil, nil, err
	}
	away := &elsewhere{answers: make(chan nodeRows, len(here.Peers)+1), done: func() {}}
	ask := func(node string, c *sdk.Angelus, r rpc.ListRequest) {
		away.asked++
		go func() {
			resp, err := c.ListWith(ctx, r)
			away.answers <- nodeRows{node: node, resp: resp, err: err}
		}()
	}
	for _, node := range here.Peers {
		theirs := req
		theirs.Own, theirs.Node, theirs.ExceptNodes = false, node, nil
		ask(node, acli, theirs)
	}
	if home != nil {
		mine := req
		mine.ExceptNodes = nil
		ask(homeNode, home, mine)
		away.done = func() { home.Close() }
	}
	return here, away, nil
}

func homeBeside(ctx context.Context, acli *sdk.Angelus) (*sdk.Angelus, string) {
	if !resolveEndpoint().configured {
		return nil, ""
	}
	home, err := sdk.DialAngelus(transport.UnixEndpoint(boot.AngelusSocketPath()))
	if err != nil {
		return nil, ""
	}
	mine, err := home.Hello(ctx)
	if err != nil || mine.Node == "" {
		home.Close()
		return nil, ""
	}
	theirs, err := acli.Hello(ctx)
	if err != nil || theirs.Node == mine.Node {
		home.Close()
		return nil, ""
	}
	return home, mine.Node
}

func (e *elsewhere) each(show func(node string, rows []rpc.FigaroInfoResponse)) {
	defer e.done()
	for range e.asked {
		a := <-e.answers
		if a.err != nil {
			printUnreachable([]rpc.NodeUnreachable{{Node: a.node, Error: a.err.Error()}})
			continue
		}
		printUnreachable(a.resp.Unreachable)
		rows, _ := dropExpired(a.resp.Figaros, time.Now().UnixMilli())
		for i := range rows {
			if rows[i].Node == "" {
				rows[i].Node = a.node
			}
		}
		if len(rows) > 0 {
			show(a.node, rows)
		}
	}
}

func printNodeRows(limit int) func(string, []rpc.FigaroInfoResponse) {
	return func(node string, figs []rpc.FigaroInfoResponse) {
		tree, roots := listTree(figs, "", 0)
		rows := tree.Rows()
		total := len(rows)
		if limit > 0 && total > limit {
			rows = rows[:limit]
		}
		width := listOutputWidth()
		fmt.Fprintf(stderrw, "\nnode %s: %d top-level aria(s) · showing %d of %d\n\n", node, len(roots), len(rows), total)
		printListRows(stdout, rows, width, false)
		if total > len(rows) {
			fmt.Fprintf(stderrw, "\n… %d more (-a for all, -n N for N)\n", total-len(rows))
		}
	}
}
