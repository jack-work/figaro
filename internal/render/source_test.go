package render

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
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
	docs["comment"] = "<!-- c -->"
	docs["comment-and-text"] = "<!-- c -->\n\ntext after a comment"
	return docs
}

// chroma picks between equally near 256-colour indices in map order, so a
// highlighted block can differ from itself in colour across renders.
func withoutEscapes(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = StripEscapes(r)
	}
	return out
}

func TestProseSourceDrawsTheRowsProseDraws(t *testing.T) {
	for name, md := range sourceDocs(t) {
		for _, w := range sourceWidths {
			want := proseUncached(md, w)
			rows, maps := ProseSource(md, w)
			if strings.Contains(md, "```") {
				want, rows = withoutEscapes(want), withoutEscapes(rows)
			}
			if len(rows) != len(want) || len(maps) != len(rows) {
				t.Fatalf("%s w%d: %d rows and %d maps, want %d rows", name, w, len(rows), len(maps), len(want))
			}
			for i := range rows {
				if rows[i] != want[i] {
					t.Fatalf("%s w%d row %d\nwant %q\ngot  %q", name, w, i, want[i], rows[i])
				}
			}
		}
	}
}

func TestEveryMappedColumnHoldsItsSourceRune(t *testing.T) {
	for name, md := range sourceDocs(t) {
		src := []rune(md)
		for _, w := range sourceWidths {
			rows, maps := ProseSource(md, w)
			for i, row := range rows {
				for col, r := range visibleRunes(row) {
					at, ok := maps[i].At(col)
					if !ok {
						continue
					}
					if at >= len(src) {
						t.Fatalf("%s w%d row %d col %d: %q maps past the source, to %d", name, w, i, col, r, at)
					}
					entity := src[at] == '&'
					softBreak := r == ' ' && unicode.IsSpace(src[at])
					if src[at] != r && !entity && !softBreak {
						t.Fatalf("%s w%d row %d col %d: %q maps to %d (%q)", name, w, i, col, r, at, string(src[min(at, len(src)-1)]))
					}
				}
			}
		}
	}
}

type tokenTally struct{ right, wrong, unmapped int }

func tallyTokens(t *testing.T, md string, width int) tokenTally {
	t.Helper()
	tokAt := map[string]int{}
	for _, m := range corpusToken.FindAllStringIndex(md, -1) {
		tokAt[md[m[0]:m[1]]] = utf8.RuneCountInString(md[:m[0]])
	}
	var tally tokenTally
	rows, maps := ProseSource(md, width)
	for i, row := range rows {
		plain := string(visibleRunes(row))
		for _, m := range corpusToken.FindAllStringIndex(plain, -1) {
			want, ok := tokAt[plain[m[0]:m[1]]]
			if !ok {
				continue
			}
			first := utf8.RuneCountInString(plain[:m[0]])
			for j := range 4 {
				got, ok := maps[i].At(first + j)
				switch {
				case !ok:
					tally.unmapped++
				case got == want+j:
					tally.right++
				default:
					tally.wrong++
					t.Errorf("w%d row %d %q: token %s rune %d maps to %d, wants %d", width, i, plain, plain[m[0]:m[1]], j, got, want+j)
				}
			}
		}
	}
	return tally
}

func TestNoTokenMapsToAnotherTokensSource(t *testing.T) {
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
		t.Logf("w%d: token runes right %d wrong %d unmapped %d", w, all.right, all.wrong, all.unmapped)
	}
}

func TestBreakpointsPerRow(t *testing.T) {
	for name, md := range map[string]string{"corpus": corpusAll(), "reply12k": benchReply(t)} {
		for _, w := range []int{40, 80, 120} {
			rows, maps := ProseSource(md, w)
			total, most := 0, 0
			for _, m := range maps {
				total += len(m)
				most = max(most, len(m))
			}
			t.Logf("%s w%d: %d rows, %.2f pieces per row, at most %d", name, w, len(rows), float64(total)/float64(max(len(rows), 1)), most)
		}
	}
}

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

func TestAColumnPastTheRowIsUnmapped(t *testing.T) {
	m := pieces([]int{-1, 4, 5, 6}, func(at int) int { return at })
	if at, ok := m.At(3); !ok || at != 6 {
		t.Fatalf("the last column maps to %d, %v; want 6", at, ok)
	}
	for _, col := range []int{4, 5, 40} {
		if at, ok := m.At(col); ok {
			t.Errorf("column %d past a row of 4 maps to %d", col, at)
		}
	}
	for name, md := range sourceDocs(t) {
		for _, w := range sourceWidths {
			rows, maps := ProseSource(md, w)
			for i, row := range rows {
				end := len(visibleRunes(row))
				if at, ok := maps[i].At(end); ok {
					t.Fatalf("%s w%d row %d: column %d past the row maps to %d", name, w, i, end, at)
				}
			}
		}
	}
}

func TestIndentedCodeEndingTheMessageIsMapped(t *testing.T) {
	for _, md := range []string{"x\n\n    code at the end", "x\n\n\tcode at the end"} {
		rows, maps := ProseSource(md, 40)
		want := utf8.RuneCountInString(md[:strings.Index(md, "code")])
		found := false
		for i, row := range rows {
			col := strings.Index(string(visibleRunes(row)), "code")
			if col < 0 {
				continue
			}
			at, ok := maps[i].At(utf8.RuneCountInString(string(visibleRunes(row))[:col]))
			found = ok && at == want
		}
		if !found {
			t.Errorf("%q: the code is unmapped", md)
		}
	}
}
