package aria

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
)

func studiedDeltas(keys int) map[string]livedoc.FormDelta {
	out := make(map[string]livedoc.FormDelta, keys)
	for i := 0; i < keys; i++ {
		k := fmt.Sprintf("@board.ent.i%05d.gh.title", i)
		out[k] = livedoc.FormDelta{Value: json.RawMessage(`"a title of sixty bytes or so, as an issue form carries it"`), Kind: livedoc.FormStudied, Event: livedoc.FormSet, Form: "@board"}
	}
	return out
}

// On 12-06 a figaro studying a 40,000-key board answered an attend's 120 KB
// tail read with every turn it had: 11 MB, because a turn's form deltas
// cost nothing against the budget.
func TestPaginate_TurnFormDeltasSpendTheBudget(t *testing.T) {
	turns := mkTurns(1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
	for i := range turns {
		turns[i].FormDeltas = studiedDeltas(400)
	}
	budget := 30 * 4096
	p := Paginate(turns, Anchor{}, Backward, budget)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parts) >= len(turns) {
		t.Fatalf("a %d-byte budget took all %d turns (%d bytes on the wire)", budget, len(p.Parts), len(raw))
	}
	if len(raw) > 2*budget {
		t.Fatalf("a %d-byte budget produced a %d-byte page", budget, len(raw))
	}
}

func TestPaginate_OneTurnWhoseDeltasExceedTheBudgetStillPages(t *testing.T) {
	turns := mkTurns(1, 1, 1)
	turns[1].FormDeltas = studiedDeltas(4000)
	p := Paginate(turns, Anchor{}, Backward, 4096)
	if len(p.Parts) != 1 || p.Parts[0].ID != 3 {
		t.Fatalf("tail page = %v, want turn 3 alone", nodesOf(p))
	}
	p = PaginateBefore(turns, Anchor{Turn: 3}, Anchor{}, 4096)
	if len(p.Parts) != 1 || p.Parts[0].ID != 2 || !p.More.Before {
		t.Fatalf("page before turn 3 = %v more=%+v, want turn 2 alone with more before", nodesOf(p), p.More)
	}
}
