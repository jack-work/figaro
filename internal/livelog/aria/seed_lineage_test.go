package aria

import (
	"strings"
	"testing"

	"github.com/jack-work/figaro/figwal/tree"
	"github.com/stretchr/testify/require"
)

func TestSeedingAsksForTheLineageOnceHoweverManyRunsItFills(t *testing.T) {
	asked := 0
	cache := NewComposedCache(tree.NewBudget(64<<20), nil, func(node string) []tree.Ref {
		asked++
		return []tree.Ref{{Node: "parent"}, {Node: node, Base: 3}}
	})
	srv := NewServer()
	srv.BindCache("child", cache)
	var turns []Turn
	for i := range 40 {
		turns = append(turns, Turn{ID: uint64(i + 1), Sealed: true, LTs: []uint64{uint64(i*10 + 1), uint64(i*10 + 9)}, Inquiry: strings.Repeat("x", 200<<10)})
	}
	asked = 0
	srv.Restore(turns)
	require.LessOrEqual(t, asked, 2, "each run read the lineage from the disk again")
}
