package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/jack-work/figaro/api/quote"
	"github.com/jack-work/figaro/sdk"
)

func forkQuotePreflight(ctx context.Context, acli *sdk.Angelus, ariaID string, wireAt forkPoint, prompt string) error {
	r, _, err := quote.Parse(prompt)
	if errors.Is(err, quote.ErrNone) {
		return nil
	}
	if err != nil {
		return err
	}
	if wireAt.isHead() {
		return nil
	}
	cut := wireAt.lt
	if cut == 0 {
		nodes, _, err := forkNodesForward(ctx, acli, ariaID, wireAt.turn)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			for _, lt := range n.LTs {
				if cut == 0 || lt < cut {
					cut = lt
				}
			}
		}
		if cut == 0 {
			return nil
		}
	}
	quoted := r.Start.LT
	if r.Span() && r.End.LT > quoted {
		quoted = r.End.LT
	}
	if quoted >= cut {
		return fmt.Errorf("the region you quoted (lt %d) is at or after the cut (lt %d), so the branch would not contain it", quoted, cut)
	}
	return nil
}
