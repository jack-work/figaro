package aria

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
)

type pageHeadRow struct {
	Name   string `json:"name"`
	Budget int    `json:"budget"`
	Turns  []struct {
		Nodes     int `json:"nodes"`
		NodeBytes int `json:"node_bytes"`
		HeadBytes int `json:"head_bytes"`
	} `json:"turns"`
	LastIsOpen bool     `json:"last_is_open"`
	Forward    []string `json:"forward"`
	Backward   []string `json:"backward"`
}

func (r pageHeadRow) build() []Turn {
	var out []Turn
	for i, spec := range r.Turns {
		id := uint64(i + 1)
		t := Turn{ID: id, Sealed: true, Inquiry: "question", LTs: []uint64{id*1000 + 1, id*1000 + 999}}
		if spec.HeadBytes > 0 {
			value := json.RawMessage(`"` + strings.Repeat("h", spec.HeadBytes-2) + `"`)
			t.FormDeltas = map[string]livedoc.FormDelta{
				"@board.brief": {Value: value, Kind: livedoc.FormStudied, Event: livedoc.FormSet, Form: "@board"},
			}
		}
		for j := range spec.Nodes {
			n := padNode(spec.NodeBytes)
			n.Src = []livedoc.Src{{LT: id*1000 + 2 + uint64(j)}}
			t.Nodes = append(t.Nodes, n)
		}
		out = append(out, t)
	}
	return out
}

func (r pageHeadRow) serve(t *testing.T, bounded bool) *Server {
	turns := r.build()
	sealed := turns
	if r.LastIsOpen {
		sealed = turns[:len(turns)-1]
	}
	s := NewServer()
	if bounded {
		s, _ = floorServer(t, sealed, 32<<10)
	} else {
		for _, turn := range sealed {
			s.Commit(turn)
		}
	}
	if r.LastIsOpen {
		open := turns[len(turns)-1]
		s.OpenInquiry(open.ID, open.Inquiry, open.FormDeltas)
		s.OpenTurn(open.ID)
		s.Update(nil, open.Nodes, 0)
	}
	return s
}

func shapeOf(p Page) string {
	var parts []string
	for _, part := range p.Parts {
		if len(part.Nodes) == 0 {
			parts = append(parts, fmt.Sprintf("%d:question", part.ID))
			continue
		}
		parts = append(parts, fmt.Sprintf("%d:%d-%d", part.ID, part.From, part.From+uint64(len(part.Nodes))-1))
	}
	return strings.Join(parts, " ")
}

func jsonBytes(t *testing.T, v any) int {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

// The head of a turn (its question and its form deltas) is on every page that
// holds a part of the turn. Charged against the turn's own messages, a head
// larger than the budget made each message a page of its own, and each page
// sent the head again: 60 messages behind a 600 KB study read as 38 MB (#390).
// Not charged at all, a page behind a huge head would go on into other turns.
func TestPaginate_AHeadNeverStopsItsOwnTurnAndAlwaysCountsForTheNext(t *testing.T) {
	raw, err := os.ReadFile("testdata/page_heads.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []pageHeadRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		full, bounded := row.serve(t, false), row.serve(t, true)
		turns := full.Turns()
		readers := []struct {
			name     string
			forward  func(at Anchor) Page
			backward func(at Anchor) Page
		}{
			{"walk",
				func(at Anchor) Page { return Paginate(turns, at, Forward, row.Budget) },
				func(at Anchor) Page { return PaginateBefore(turns, at, Anchor{}, row.Budget) }},
			{"server",
				func(at Anchor) Page { return full.Read(at, row.Budget) },
				func(at Anchor) Page { return full.ReadBefore(at, Anchor{}, row.Budget) }},
			{"bounded server",
				func(at Anchor) Page { return bounded.Read(at, row.Budget) },
				func(at Anchor) Page { return bounded.ReadBefore(at, Anchor{}, row.Budget) }},
		}
		for _, reader := range readers {
			for _, dir := range []struct {
				name string
				read func(Anchor) Page
				next func(Page) *Anchor
				want []string
			}{
				{"forward", reader.forward, func(p Page) *Anchor { return p.Next }, row.Forward},
				{"backward", reader.backward, func(p Page) *Anchor { return p.Prev }, row.Backward},
			} {
				t.Run(row.Name+"/"+reader.name+"/"+dir.name, func(t *testing.T) {
					checkPageHeads(t, turns, row.Budget, dir.read, dir.next, dir.want)
				})
			}
		}
	}
}

func checkPageHeads(t *testing.T, turns []Turn, budget int, read func(Anchor) Page, next func(Page) *Anchor, want []string) {
	units, messages, heads, largest := 0, 0, 0, 0
	for _, turn := range turns {
		units += max(len(turn.Nodes), 1)
		messages += jsonBytes(t, turn.Nodes)
		head := jsonBytes(t, turn.FormDeltas)
		heads += head
		largest = max(largest, head)
	}
	var got []string
	total, seen := 0, map[Anchor]int{}
	for at := (Anchor{}); ; {
		p := read(at)
		got = append(got, shapeOf(p))
		total += jsonBytes(t, p)
		cost := 0
		for _, part := range p.Parts {
			whole := turns[part.ID-1]
			if !reflect.DeepEqual(part.FormDeltas, whole.FormDeltas) {
				t.Errorf("page %d holds turn %d without its form deltas", len(got), part.ID)
			}
			cost += turnHeadSize(whole)
			for i := range max(len(part.Nodes), 1) {
				cost += unitSize(whole, int(part.From)+i)
				seen[Anchor{Turn: part.ID, Node: part.From + uint64(i)}]++
			}
		}
		if len(p.Parts) > 1 && cost > budget {
			t.Errorf("page %d (%s) goes over %d turns and costs %d of a budget of %d", len(got), shapeOf(p), len(p.Parts), cost, budget)
		}
		to := next(p)
		if to == nil {
			break
		}
		if len(got) > units {
			t.Fatalf("the walk did not end after %d pages", len(got))
		}
		at = *to
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%d pages, want %d\n got %q\nwant %q", len(got), len(want), got, want)
	}
	for _, turn := range turns {
		for i := range max(len(turn.Nodes), 1) {
			if n := seen[Anchor{Turn: turn.ID, Node: uint64(i)}]; n != 1 {
				t.Errorf("turn %d message %d was read %d times", turn.ID, i, n)
			}
		}
	}
	const framing = 512
	if most := messages + heads + (len(want)-1)*largest + (len(want)+len(turns))*framing; total > most {
		t.Errorf("all pages together are %d bytes, want at most %d: the messages, each head once, and one head for each further page", total, most)
	}
}
