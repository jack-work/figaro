package cli

import (
	"context"
	"fmt"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/sdk/aria"
)

const showPageBytes = 512 << 10

type pageReader func(context.Context, rpc.ReadRequest) (aria.Page, error)

type showTurns struct {
	turns  []aria.TurnPart
	atHead bool
	atTail bool
	pages  int
}

func gatherShowTurns(ctx context.Context, read pageReader, figaroID string, opts showOpts) (showTurns, error) {
	var w showTurns
	if opts.from >= 0 {
		return gatherForward(ctx, read, figaroID, opts)
	}
	var at aria.Anchor
	if opts.before >= 0 {
		at = aria.Anchor{Turn: uint64(opts.before)}
	}
	for {
		page, err := read(ctx, rpc.ReadRequest{
			FigaroID: figaroID, At: at, Backward: true, Limit: showPageBytes,
		})
		if err != nil {
			return w, err
		}
		w.pages++
		got, err := joinParts(nil, page.Parts)
		if err != nil {
			return w, err
		}
		if len(got) == 0 {
			w.atHead = true
			return w, nil
		}
		if w.pages == 1 {
			w.atTail = !page.More.After && opts.before < 0
		}
		if w.turns, err = joinParts(got, w.turns); err != nil {
			return w, err
		}
		if !page.More.Before || page.Prev == nil {
			w.atHead = true
			return w, nil
		}
		at = *page.Prev
		if turnsSatisfy(w, opts) {
			return w, nil
		}
	}
}

func gatherForward(ctx context.Context, read pageReader, figaroID string, opts showOpts) (showTurns, error) {
	var w showTurns
	at := aria.Anchor{Turn: uint64(max(opts.from, 0))}
	var until aria.Anchor
	if opts.to >= 0 {
		until = aria.Anchor{Turn: uint64(opts.to) + 1}
	}
	for {
		page, err := read(ctx, rpc.ReadRequest{
			FigaroID: figaroID, At: at, Until: until, Limit: showPageBytes,
		})
		if err != nil {
			return w, err
		}
		w.pages++
		if len(page.Parts) == 0 {
			w.atTail = true
			return w, nil
		}
		if w.pages == 1 {
			w.atHead = !page.More.Before
		}
		if w.turns, err = joinParts(w.turns, page.Parts); err != nil {
			return w, err
		}
		if !page.More.After || page.Next == nil {
			w.atTail = true
			return w, nil
		}
		if opts.to >= 0 && page.Next.Turn > uint64(opts.to) {
			return w, nil
		}
		if !anchorBefore(at, *page.Next) {
			return w, fmt.Errorf("read at turn %d node %d did not advance: next is turn %d node %d", at.Turn, at.Node, page.Next.Turn, page.Next.Node)
		}
		at = *page.Next
	}
}

func anchorBefore(a, b aria.Anchor) bool {
	return a.Turn < b.Turn || (a.Turn == b.Turn && a.Node < b.Node)
}

func joinParts(held, parts []aria.TurnPart) ([]aria.TurnPart, error) {
	out := append([]aria.TurnPart(nil), held...)
	for _, part := range parts {
		n := len(out)
		if n == 0 || out[n-1].ID != part.ID {
			part.Nodes = append([]livedoc.Node(nil), part.Nodes...)
			out = append(out, part)
			continue
		}
		prev := &out[n-1]
		if end := prev.From + uint64(len(prev.Nodes)); part.From != end {
			return nil, fmt.Errorf("turn %d read with a gap: one piece ends at node %d, the next starts at node %d", part.ID, end, part.From)
		}
		head, from := prev.ClippedHead, prev.From
		nodes := append(append([]livedoc.Node(nil), prev.Nodes...), part.Nodes...)
		*prev = part
		prev.From, prev.ClippedHead, prev.Nodes = from, head, nodes
	}
	return out, nil
}

func turnsSatisfy(w showTurns, opts showOpts) bool {
	if opts.all {
		return w.atHead
	}
	if len(w.turns) == 0 {
		return false
	}
	switch {
	case opts.before >= 0:
		n := 0
		for _, t := range w.turns {
			if t.ID < uint64(opts.before) {
				n++
			}
		}
		return opts.last > 0 && n > opts.last
	default:
		return opts.last > 0 && len(w.turns) > opts.last
	}
}

func selectShowRange(ts []aria.TurnPart, opts showOpts) (lo, hi int) {
	if len(ts) == 0 {
		return 0, 0
	}
	switch {
	case opts.all:
		return 0, len(ts)
	case opts.from >= 0:
		lo = len(ts)
		hi = len(ts)
		for i, t := range ts {
			if t.ID >= uint64(opts.from) && i < lo {
				lo = i
			}
			if opts.to >= 0 && t.ID > uint64(opts.to) {
				hi = i
				break
			}
		}
		if lo > hi {
			lo = hi
		}
		return lo, hi
	case opts.before >= 0:
		hi = len(ts)
		for i, t := range ts {
			if t.ID >= uint64(opts.before) {
				hi = i
				break
			}
		}
		lo = hi - opts.last
		if lo < 0 {
			lo = 0
		}
		return lo, hi
	default:
		hi = len(ts)
		lo = hi - opts.last
		if lo < 0 {
			lo = 0
		}
		return lo, hi
	}
}
