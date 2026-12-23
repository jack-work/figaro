package aria

import (
	"encoding/json"
	"sort"

	"github.com/jack-work/figaro/api/livedoc"
)

func nodeSize(n livedoc.Node) int {
	b, err := json.Marshal(n)
	if err != nil {
		return 1
	}
	return len(b)
}

func turnHeadSize(t Turn) int {
	n := formDeltaBytes(t.FormDeltas)
	if len(t.Nodes) > 0 {
		n += len(t.Inquiry)
	}
	return n
}

const formDeltaFraming = 48

func formDeltaBytes(deltas map[string]livedoc.FormDelta) int {
	n := 0
	for k, d := range deltas {
		n += len(k) + len(d.Value) + len(d.Prev) + len(d.Form) + formDeltaFraming
	}
	return n
}

type cursor struct{ turn, node int }

func units(t Turn) int {
	if n := len(t.Nodes); n > 0 {
		return n
	}
	if t.Inquiry != "" || len(t.InquirySegments) > 0 {
		return 1
	}
	return 0
}

func unitSize(t Turn, i int) int {
	if i < len(t.Nodes) {
		return nodeSize(t.Nodes[i])
	}
	return len(t.Inquiry) + 1
}

func locate(turns []Turn, a Anchor, dir Direction) (cursor, bool) {
	if len(turns) == 0 {
		return cursor{}, false
	}
	last := len(turns) - 1
	tail := cursor{last, units(turns[last]) - 1}
	if tail.node < 0 {
		tail.node = 0
	}
	if a.Zero() {
		if dir == Backward {
			return tail, true
		}
		return cursor{0, 0}, true
	}
	if a.Turn > turns[last].ID {
		if dir == Forward {
			return cursor{}, false
		}
		return tail, true
	}
	if a.Turn < turns[0].ID {
		if dir == Backward {
			return cursor{}, false
		}
		return cursor{0, 0}, true
	}
	ti := sort.Search(len(turns), func(i int) bool { return turns[i].ID > a.Turn }) - 1
	if ti < 0 {
		ti = 0
	}
	ni := int(a.Node)
	if n := units(turns[ti]); ni >= n {
		ni = n - 1
	}
	if ni < 0 {
		ni = 0
	}
	return cursor{ti, ni}, true
}

func step(turns []Turn, c cursor, dir Direction) (cursor, bool) {
	if dir == Backward {
		if c.node > 0 {
			return cursor{c.turn, c.node - 1}, true
		}
		for t := c.turn - 1; t >= 0; t-- {
			if n := units(turns[t]); n > 0 {
				return cursor{t, n - 1}, true
			}
		}
		return c, false
	}
	if c.node+1 < units(turns[c.turn]) {
		return cursor{c.turn, c.node + 1}, true
	}
	for t := c.turn + 1; t < len(turns); t++ {
		if units(turns[t]) > 0 {
			return cursor{t, 0}, true
		}
	}
	return c, false
}

func below(c, f cursor) bool {
	return c.turn < f.turn || (c.turn == f.turn && c.node < f.node)
}

func floorAt(turns []Turn, f Anchor) (cursor, bool) {
	for ti := sort.Search(len(turns), func(i int) bool { return turns[i].ID >= f.Turn }); ti < len(turns); ti++ {
		n := uint64(units(turns[ti]))
		if n == 0 {
			continue
		}
		if turns[ti].ID != f.Turn {
			return cursor{ti, 0}, true
		}
		if f.Node < n {
			return cursor{ti, int(f.Node)}, true
		}
	}
	return cursor{}, false
}

func Paginate(turns []Turn, at Anchor, dir Direction, budget int) Page {
	return paginate(turns, at, dir, budget, Anchor{})
}

func PaginateUntil(turns []Turn, at, until Anchor, budget int) Page {
	return paginate(turns, at, Forward, budget, until)
}

func paginate(turns []Turn, at Anchor, dir Direction, budget int, bound Anchor) Page {
	if len(turns) == 0 || budget <= 0 {
		return Page{}
	}
	stop, floored, ceiled := cursor{}, dir == Backward && !bound.Zero(), false
	if floored {
		var ok bool
		if stop, ok = floorAt(turns, bound); !ok {
			return Page{}
		}
	}
	if dir == Forward && !bound.Zero() {
		stop, ceiled = floorAt(turns, bound)
	}
	outside := func(c cursor) bool {
		return (floored && below(c, stop)) || (ceiled && !below(c, stop))
	}
	start, ok := locate(turns, at, dir)
	if !ok {
		return Page{}
	}
	if units(turns[start.turn]) == 0 {
		if next, ok := step(turns, start, dir); ok {
			start = next
		} else {
			return Page{}
		}
	}
	if outside(start) {
		return Page{}
	}

	spent, end, entered := 0, start, start.turn
	for c, ok := start, true; ok; c, ok = step(turns, c, dir) {
		if outside(c) {
			break
		}
		sz := unitSize(turns[c.turn], c.node)
		if c.turn != entered {
			if entered == start.turn {
				sz += turnHeadSize(turns[start.turn])
			}
			sz += turnHeadSize(turns[c.turn])
			entered = c.turn
		}
		if c != start && spent+sz > budget {
			break
		}
		spent += sz
		end = c
	}

	lo, hi := start, end
	if dir == Backward {
		lo, hi = end, start
	}

	p := Page{Parts: assemble(turns, lo, hi)}
	_, hasPrev := step(turns, lo, Backward)
	next, hasNext := step(turns, hi, Forward)
	p.More.Before, p.More.After = hasPrev, hasNext
	if hasPrev {
		a := anchorAt(turns, lo)
		p.Prev = &a
	}
	if hasNext {
		a := anchorAt(turns, next)
		p.Next = &a
	}
	return p
}

func anchorAt(turns []Turn, c cursor) Anchor {
	return Anchor{Turn: turns[c.turn].ID, Node: uint64(c.node)}
}

func PaginateBefore(turns []Turn, at, floor Anchor, budget int) Page {
	if len(turns) == 0 {
		return Page{}
	}
	if !at.Zero() && at.Turn <= turns[len(turns)-1].ID {
		start, ok := locate(turns, at, Backward)
		if !ok {
			return Page{}
		}
		prev, ok := step(turns, start, Backward)
		if !ok {
			return Page{}
		}
		at = Anchor{Turn: turns[prev.turn].ID, Node: uint64(prev.node)}
	}
	return paginate(turns, at, Backward, budget, floor)
}

func assemble(turns []Turn, lo, hi cursor) []TurnPart {
	parts := make([]TurnPart, 0, hi.turn-lo.turn+1)
	for ti := lo.turn; ti <= hi.turn; ti++ {
		t := turns[ti]
		first, last := 0, len(t.Nodes)-1
		if ti == lo.turn {
			first = lo.node
		}
		if ti == hi.turn {
			last = hi.node
		}
		if len(t.Nodes) == 0 {
			if units(t) == 0 {
				continue
			}
			parts = append(parts, TurnPart{Turn: t, From: 0})
			continue
		}
		if first > last {
			continue
		}
		part := TurnPart{
			Turn:        t,
			From:        uint64(first),
			ClippedHead: first > 0,
			ClippedTail: last < len(t.Nodes)-1,
		}
		part.Nodes = t.Nodes[first : last+1]
		if t.Live != nil && uint64(last) < t.Live.From {
			part.Live = nil
		}
		parts = append(parts, part)
	}
	return parts
}
