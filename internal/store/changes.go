package store

import (
	"slices"
	"sync"
)

type changeLog struct {
	mu  sync.Mutex
	seq uint64
	at  map[string]uint64
}

func (c *changeLog) mark(ids ...string) {
	if len(ids) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at == nil {
		c.at = map[string]uint64{}
	}
	c.seq++
	for _, id := range ids {
		if id != "" {
			c.at[id] = c.seq
		}
	}
}

func (c *changeLog) since(seq uint64) ([]string, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq >= c.seq {
		return nil, c.seq
	}
	var ids []string
	for id, at := range c.at {
		if at > seq {
			ids = append(ids, id)
		}
	}
	return ids, c.seq
}

func (c *changeLog) of(id string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at[id]
}

func (c *changeLog) now() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seq
}

func (s *XwalStore) markTopologyChanges(prev, next map[string]NodeView) {
	if prev == nil {
		return
	}
	var ids, moved []string
	for id, n := range next {
		was, ok := prev[id]
		if !ok || was.Parent != n.Parent || was.Present != n.Present || was.Kind != n.Kind || was.Stump != n.Stump || was.Trunk != n.Trunk {
			ids = append(ids, id)
		}
		if ok && was.Parent != n.Parent {
			moved = append(moved, id)
		}
	}
	for id := range prev {
		if _, ok := next[id]; !ok {
			ids = append(ids, id)
		}
	}
	s.changes.mark(append(ids, descendantsOf(next, moved)...)...)
}

func descendantsOf(nodes map[string]NodeView, roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	children := map[string][]string{}
	for id, n := range nodes {
		if n.Parent != "" {
			children[n.Parent] = append(children[n.Parent], id)
		}
	}
	seen := map[string]bool{}
	var out []string
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, c := range children[id] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				queue = append(queue, c)
			}
		}
	}
	return out
}

func (b *XwalBackend) ChangeSeq() uint64 {
	b.store.topologySnapshot()
	return b.store.changes.now()
}

func (b *XwalBackend) ChangedSince(seq uint64) ([]string, uint64) {
	b.store.topologySnapshot()
	return b.store.changes.since(seq)
}
