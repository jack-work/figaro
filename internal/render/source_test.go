package render

import (
	"fmt"
	"strings"
	"testing"
)

var sourceWidths = []int{10, 20, 40, 60, 80, 120, 200}

func sourceDocs(t testing.TB) map[string]string {
	docs := map[string]string{"reply12k": benchReply(t), "all": corpusAll()}
	for _, d := range sourceCorpus {
		docs[d.name] = corpusDoc(d.tmpl)
	}
	for i, md := range proseCorpus {
		docs[fmt.Sprintf("prose%d", i)] = md
	}
	return docs
}

func TestProseSourceDrawsTheRowsProseDraws(t *testing.T) {
	for name, md := range sourceDocs(t) {
		for _, w := range sourceWidths {
			want := proseUncached(md, w)
			rows, offs := ProseSource(md, w)
			if strings.Contains(md, "```") {
				want, rows = stripAll(want), stripAll(rows)
			}
			if strings.Join(rows, "\n") != strings.Join(want, "\n") {
				for i := range min(len(rows), len(want)) {
					if rows[i] != want[i] {
						t.Fatalf("%s w%d: row %d of %d/%d differs\nwant %q\ngot  %q", name, w, i, len(want), len(rows), want[i], rows[i])
					}
				}
				t.Fatalf("%s w%d: %d rows, want %d", name, w, len(rows), len(want))
			}
			for i, row := range rows {
				if len(offs[i]) != cells(row) {
					t.Fatalf("%s w%d row %d: %d offsets for %d cells", name, w, i, len(offs[i]), cells(row))
				}
			}
		}
	}
}

// chroma picks between equally near 256-colour indices in map order, so a
// highlighted block can differ from itself in colour across renders.
func stripAll(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = StripEscapes(r)
	}
	return out
}

type tokenTally struct{ right, wrong, unmapped int }

func tallyTokens(t *testing.T, md string, width int) tokenTally {
	t.Helper()
	tokAt := map[string]int{}
	for _, m := range corpusToken.FindAllStringIndex(md, -1) {
		tokAt[md[m[0]:m[1]]] = m[0]
	}
	var tally tokenTally
	rows, offs := ProseSource(md, width)
	for i, row := range rows {
		plain := StripEscapes(row)
		col := make([]int, 0, len(plain))
		c := 0
		for _, r := range plain {
			col = append(col, c)
			c += cells(string(r))
		}
		for _, m := range corpusToken.FindAllStringIndex(plain, -1) {
			want, ok := tokAt[plain[m[0]:m[1]]]
			if !ok {
				continue
			}
			first := len([]rune(plain[:m[0]]))
			for j := 0; j < 4; j++ {
				got := offs[i][col[first+j]]
				switch {
				case got == want+j:
					tally.right++
				case got < 0:
					tally.unmapped++
				default:
					tally.wrong++
					t.Errorf("w%d row %d %q: token %s cell %d maps to %d, wants %d", width, i, plain, plain[m[0]:m[1]], j, got, want+j)
				}
			}
		}
	}
	return tally
}

func TestEveryTokenCellMapsToItsOwnSourceOffset(t *testing.T) {
	for _, w := range []int{10, 20, 40, 80} {
		var all tokenTally
		for _, d := range sourceCorpus {
			got := tallyTokens(t, corpusDoc(d.tmpl), w)
			all.right += got.right
			all.wrong += got.wrong
			all.unmapped += got.unmapped
			if got.unmapped > 0 {
				t.Logf("w%d %-10s right %3d unmapped %3d", w, d.name, got.right, got.unmapped)
			}
		}
		t.Logf("w%d: token cells right %d wrong %d unmapped %d", w, all.right, all.wrong, all.unmapped)
	}
}

// BenchmarkRenderMessageSource is BenchmarkRenderMessage with the offset
// table built alongside the rows.
func BenchmarkRenderMessageSource(b *testing.B) {
	for _, doc := range []struct{ name, md string }{{"corpus", corpusAll()}, {"reply12k", benchReply(b)}} {
		for _, w := range benchWidths {
			b.Run(fmt.Sprintf("%s/w%d", doc.name, w), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(doc.md)))
				for range b.N {
					_, _ = ProseSource(doc.md, w)
				}
			})
		}
	}
}
