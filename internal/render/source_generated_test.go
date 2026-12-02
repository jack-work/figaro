package render

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

var generatedFragments = []string{
	"# Heading {}\n\n", "## Sub {}\n\n", "Some paragraph text with the {} of a long line that has to wrap around at several widths.\n\n",
	"**bold {}** and _ital {}_ and `code {}` and ~~strike {}~~ ", "[link {}](https://example.com/x/{}/y) ", "<https://example.org/{}> ",
	"- item {}\n- item {} with **b**\n  - nested {}\n    - deeper {}\n", "1. one {}\n2. two {}\n10. ten {}\n", "> quote {} line that is long enough to wrap around the width\n>\n> > nested {}\n\n",
	"```go\nfunc {}() int {\n\treturn 1 // a long comment line that exceeds ten columns for sure\n}\n```\n\n", "```\nplain {} fence\n```\n\n", "    indented {} code\n\n",
	"| a | b |\n|---|---:|\n| {} | 中文 |\n| the {} of | 😀 |\n\n", "| h1 | h2 | h3 |\n|:--|:-:|--:|\n| a | b | c |\n\n", "---\n\n",
	"line one {}  \nline two {}\\\nline three\n\n", "line a\nline b\nline c\n\n", "<div>\n{}\n</div>\n\n", "<!-- c {} -->\n\n", "![alt {}](https://e.com/i.png) ",
	"日本語の{}テキストは幅が二倍です。これは折り返されるべき長い行で。\n\n", "Done ✅ {} 🚀 {} 🐛.\n\n", "\\*escaped\\* &amp; &copy; {}\n\n", "\n\n", "trailing spaces   \n\n", "\ttab {}\n\n",
	"[r]: https://example.com/ref\n\nsee [x][r] {}\n\n", "Title {}\n=====\n\n", "Sub {}\n-----\n\n", "* * *\n\n", "- [ ] todo {}\n- [x] done {}\n\n", "a very-long-hyphenated-word-that-needs-breaking-somewhere-at-small-widths {}\n\n",
}

func generatedMarkdown(r *rand.Rand) string {
	var b strings.Builder
	n := 1 + r.Intn(8)
	for i := 0; i < n; i++ {
		f := generatedFragments[r.Intn(len(generatedFragments))]
		b.WriteString(strings.ReplaceAll(f, "{}", fmt.Sprintf("w%d", r.Intn(100))))
	}
	s := b.String()
	if r.Intn(6) == 0 {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}

func tokName(n int) string {
	const a = "bcdfghjklmnpqrstvwxz"
	var b [4]byte
	for i := 3; i >= 0; i-- {
		b[i] = a[n%len(a)]
		n /= len(a)
	}
	return string(b[:])
}

func TestNoGeneratedTokenMapsToAnotherTokensSource(t *testing.T) {
	r := rand.New(rand.NewSource(99))
	right, wrong, unmapped := 0, 0, 0
	shown := 0
	next := 0
	for doc := 0; doc < 300; doc++ {
		var b strings.Builder
		gen := map[string]bool{}
		n := 1 + r.Intn(8)
		for i := 0; i < n; i++ {
			f := generatedFragments[r.Intn(len(generatedFragments))]
			for strings.Contains(f, "{}") {
				gen[tokName(next)] = true
				f = strings.Replace(f, "{}", tokName(next), 1)
				next++
			}
			b.WriteString(f)
		}
		md := b.String()
		if r.Intn(6) == 0 {
			md = strings.ReplaceAll(md, "\n", "\r\n")
		}
		mdr := []rune(md)
		for _, width := range []int{10, 13, 20, 40, 80} {
			rows, maps := ProseSource(md, width)
			for ri, row := range rows {
				vis := visibleRunes(row)
				for ci := 0; ci+4 <= len(vis); ci++ {
					tok := string(vis[ci : ci+4])
					if !gen[tok] {
						continue
					}
					want := indexRunes(mdr, tok)
					if want < 0 {
						continue
					}
					ok, bad, none := 0, 0, 0
					for k := 0; k < 4; k++ {
						at, found := maps[ri].At(ci + k)
						switch {
						case !found:
							none++
						case at == want+k:
							ok++
						default:
							bad++
						}
					}
					switch {
					case bad > 0:
						wrong++
						if shown < 5 {
							shown++
							t.Logf("WRONG doc %d width %d row %d col %d tok %s: %q", doc, width, ri, ci, tok, row)
						}
					case none == 4:
						unmapped++
					default:
						right++
					}
				}
			}
		}
	}
	t.Logf("right %d wrong %d unmapped %d", right, wrong, unmapped)
	if wrong > 0 {
		t.Fatalf("%d tokens mapped to the wrong source offset", wrong)
	}
}

func indexRunes(hay []rune, tok string) int {
	t := []rune(tok)
	for i := 0; i+len(t) <= len(hay); i++ {
		match := true
		for k := range t {
			if hay[i+k] != t[k] {
				match = false
				break
			}
		}
		if match && (i+len(t) == len(hay) || !strings.ContainsRune("bcdfghjklmnpqrstvwxz", hay[i+len(t)])) && (i == 0 || !strings.ContainsRune("bcdfghjklmnpqrstvwxz", hay[i-1])) {
			return i
		}
	}
	return -1
}

func TestGeneratedDocumentsDrawTheSameRowsWithoutPanicking(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	edge := []string{"", "\n", "\r\n", "   ", "\t", "<!-- c -->", "\x1b[31mred\x1b[0m", "a", "# ", "```", "```go", "| a |", "|---|", "> ", "- ", "1. ", strings.Repeat("word ", 20000), strings.Repeat("x", 100000), "日本語\u200b中文", "👨\u200d👩\u200d👧 family", "a\u0301\u0301\u0301", "\u2060\u2063\u2064 marks"}
	docs := append([]string{}, edge...)
	for i := 0; i < 200; i++ {
		docs = append(docs, generatedMarkdown(r))
	}
	bad := 0
	for di, md := range docs {
		for _, width := range []int{1, 2, 5, 9, 10, 20, 80, 200} {
			func() {
				defer func() {
					if e := recover(); e != nil {
						bad++
						t.Errorf("doc %d width %d: panic %v", di, width, e)
					}
				}()
				a := Prose(md, width)
				b, maps := ProseSource(md, width)
				if len(a) != len(b) || len(b) != len(maps) {
					bad++
					if width == 20 {
						t.Errorf("doc %d width %d: Prose %d rows, ProseSource %d rows; md=%.200q", di, width, len(a), len(b), md)
					}
					return
				}
				for i := range a {
					if string(visibleRunes(a[i])) != string(visibleRunes(b[i])) {
						bad++
						t.Errorf("doc %d width %d row %d differs: %q vs %q", di, width, i, a[i], b[i])
						return
					}
					prev := -1
					for _, p := range maps[i] {
						if p.Col < prev {
							bad++
							t.Errorf("doc %d width %d row %d: pieces not ascending", di, width, i)
							return
						}
						prev = p.Col
					}
				}
			}()
			if bad > 40 {
				return
			}
		}
	}
}
