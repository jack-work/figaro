package angelus

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/jack-work/figaro/internal/hierarchy"
)

type modelNode struct {
	parent  string
	live    bool
	quota   int
	capped  bool
	lowered int
}

type quotaModel map[string]*modelNode

func (m quotaModel) used(id string) int {
	n := 0
	for c, node := range m {
		if node.parent == id {
			n += m.charge(c)
		}
	}
	return n
}

func (m quotaModel) charge(id string) int {
	n := m[id]
	switch {
	case !n.live:
		return m.used(id)
	case n.capped:
		return 1 + max(n.quota, m.used(id))
	}
	return 1 + m.used(id)
}

func (m quotaModel) nodes() []fanoutNode {
	var out []fanoutNode
	for id, n := range m {
		out = append(out, fanoutNode{id: id, parent: n.parent, live: n.live, quota: n.quota, capped: n.capped})
	}
	return out
}

func (m quotaModel) live() []string {
	var out []string
	for id, n := range m {
		if n.live {
			out = append(out, id)
		}
	}
	return out
}

func (m quotaModel) under(id, root string) bool {
	for cur := id; cur != ""; cur = m[cur].parent {
		if cur == root {
			return true
		}
	}
	return false
}

func requireModel(t *testing.T, c *fanoutCache, m quotaModel, step string) {
	t.Helper()
	for id, n := range m {
		b := c.budget(id)
		if want := m.used(id); b.used != want {
			t.Fatalf("%s: %s uses %d in the cache, %d in the model", step, id, b.used, want)
		}
		n.lowered = min(n.lowered, b.used)
		if n.live && n.capped && b.used > max(n.quota, n.lowered) {
			t.Fatalf("%s: %s uses %d of quota %d", step, id, b.used, n.quota)
		}
	}
	if d := c.drift(m.nodes(), nil); len(d) != 0 {
		t.Fatalf("%s: the cache drifted from a rebuild: %+v", step, d)
	}
}

// Random forks, retirements, reparents, re-grants (lowerings below use
// included) and hard successions keep the cache equal to a model that
// recounts the tree, and no live capped figaro ever grows past its quota:
// one lowered below its use only shrinks back under it.
func TestRandomTopologyChangesKeepEveryQuotaAgainstAModel(t *testing.T) {
	for seed := uint64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewPCG(seed, 7))
		m := quotaModel{"king": {live: true, quota: 12, capped: true}}
		c := newFanoutCache()
		c.reset(m.nodes(), nil)
		next := 0
		for step := range 300 {
			live := m.live()
			x := live[r.IntN(len(live))]
			name := fmt.Sprintf("seed %d step %d", seed, step)
			switch op := r.IntN(10); {
			case op < 4:
				n := &modelNode{parent: x, live: true}
				if r.IntN(2) == 0 {
					n.quota, n.capped = r.IntN(3), true
				}
				charge := 1
				if n.capped {
					charge += n.quota
				}
				if c.fits(x, charge) != nil {
					continue
				}
				next++
				id := fmt.Sprintf("n%d", next)
				m[id] = n
				c.put(fanoutNode{id: id, parent: x, live: true, quota: n.quota, capped: n.capped})
			case op < 6:
				if x == "king" {
					continue
				}
				m[x].live = false
				c.setLive(x, false)
			case op < 8:
				to := live[r.IntN(len(live))]
				if x == "king" || m.under(to, x) {
					continue
				}
				if c.fitsMoves([]hierarchy.Move{{Node: x, To: to}}) != nil {
					continue
				}
				m[x].parent = to
				c.moveAll([]hierarchy.Move{{Node: x, To: to}})
			case op < 9:
				if x == "king" {
					continue
				}
				q := r.IntN(4)
				from, d, used := c.chargeChange(x, q, true)
				if c.fits(from, d) != nil {
					continue
				}
				m[x].quota, m[x].capped, m[x].lowered = q, true, used
				c.setOwn(x, q, true)
			default:
				if x == "king" || c.over(x) != nil {
					continue
				}
				next++
				y := fmt.Sprintf("n%d", next)
				m[y] = &modelNode{parent: x, live: true, capped: true}
				c.put(fanoutNode{id: y, parent: x, live: true, capped: true})
				gp := m[x].parent
				m[y].parent, m[x].parent = gp, y
				c.moveAll([]hierarchy.Move{{Node: y, To: gp}})
				c.moveAll([]hierarchy.Move{{Node: x, To: y}})
				m[y].quota, m[y].capped, m[y].lowered = m[x].quota, m[x].capped, m[x].lowered
				c.setOwn(y, m[x].quota, m[x].capped)
				m[x].capped = false
				c.setOwn(x, 0, false)
				m[x].live = false
				c.setLive(x, false)
			}
			requireModel(t, c, m, name)
		}
	}
}
