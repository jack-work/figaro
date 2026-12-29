package store

import (
	"encoding/json"
	"math/rand"
	"slices"
	"sort"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/topo"
	"github.com/stretchr/testify/require"
)

func TestTheDrawnIndexAgreesWithAWalkAfterEveryBirthMoveReapAndDelete(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	require.NoError(t, err)
	defer be.Close()
	tree, err := OpenTopologyTree(be.store, dir)
	require.NoError(t, err)
	be.store.SetTree(tree)
	ids := []string{mustNewAriaTB(t, be)}
	rng := rand.New(rand.NewSource(7))
	pick := func() string { return ids[rng.Intn(len(ids))] }

	agree := func(step int, did string) {
		at := be.store.TopologyAdjacency()
		snap, _ := tree.form.Snapshot()
		edges := edgesOf(snap)
		kids := topo.ChildIndex(at, func(id string) (string, bool) {
			if up, drawn := edges[id]; drawn {
				return up, true
			}
			return at.From(id)
		})
		require.Equal(t, edges, tree.Edges(), "step %d, %s", step, did)
		normalized := true
		for id := range edges {
			normalized = normalized && tree.freeOfAncestry(id)
		}
		require.Equal(t, normalized, tree.Normalized(), "step %d, %s", step, did)
		for _, id := range ids {
			require.ElementsMatch(t, kids[id], tree.Children(id), "step %d, %s: children of %s", step, did, id)
			require.ElementsMatch(t, topo.DescendantClosure(kids, id), tree.DeleteSet(id), "step %d, %s: under %s", step, did, id)
			var under []string
			for _, e := range be.Reaped() {
				if e.Root == id {
					under = append(under, e.ID)
				}
			}
			var indexed []string
			for _, e := range be.ReapedUnder(id) {
				indexed = append(indexed, e.ID)
			}
			sort.Strings(under)
			require.Equal(t, under, indexed, "step %d, %s: reaped with %s", step, did, id)
		}
	}

	for step := range 160 {
		did := ""
		switch op := rng.Intn(6); {
		case op < 2 || len(ids) < 4:
			did = "birth"
			kid, _, err := be.ForkWith(pick(), 0, birthPatch("x"))
			require.NoError(t, err)
			ids = append(ids, kid)
		case op == 2:
			did = "move"
			node, up := pick(), pick()
			if slices.Contains(tree.DeleteSet(node), up) {
				continue
			}
			require.NoError(t, tree.Write(map[string]string{node: up}, nil))
		case op == 3:
			did = "restore the home"
			require.NoError(t, tree.Write(nil, []string{pick()}))
		case op == 4:
			did = "reap or unreap"
			raw, _ := json.Marshal(pick())
			patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{ReapedKey: raw}, nil)
			if rng.Intn(3) == 0 {
				patch = form.Build(form.Snapshot{}, nil, []string{ReapedKey})
			}
			_, err := be.ApplyFormPrivileged(pick(), patch)
			require.NoError(t, err)
		default:
			did = "delete"
			id := pick()
			if len(tree.DeleteSet(id)) != 1 || len(be.store.deleteOrphans(id)) > 0 {
				continue
			}
			require.NoError(t, be.Remove(id, false))
			be.ReapedForget(id)
			ids = slices.DeleteFunc(ids, func(x string) bool { return x == id })
		}
		agree(step, did)
	}
}
