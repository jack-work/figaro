package render

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// sourceCorpus exercises what breaks a rendered-to-source mapping: dropped
// stretches, wrapped prose, nesting, tables, wide runes, escapes and
// entities. Each {} becomes a token unique within its document.
var sourceCorpus = []struct{ name, tmpl string }{
	{"refdef", "first {} para uses [the ref][r] here.\n\n[r]: https://example.com/a/very/long/path/that/goes/on/and/on/and/on/for/more/than/fifty/runes/for/sure.html\n\nsecond {} para after the {} definition."},
	{"comment", "first {} para\n\n<!-- a long html comment that goes on and on and on and on and on and on and on and on and on -->\n\nsecond {} para after the {} comment."},
	{"image", "an image ![alt {}](https://example.com/very/long/path/that/goes/on/and/on/and/on/for/more/than/fifty/runes/img.png) then {} and {}."},
	{"longsep", "| a | b |\n|:--------------------------------|---------------------------------------:|\n| {} | {} |"},
	{"fenceinfo", "```go title=\"a very long fence info string that goes on and on and on and on and on and on and on\"\nfunc {}() {}\n```\nafter {}"},
	{"setext", "title {}\n==========================================\n\nbody {} of the {}\n---\nmore {}"},
	{"indented", "text {}\n\n    code {} indented\n    more {}\n\nafter {}"},
	{"paragraph", "the {} of the retry and the {} loop is the {} that the {} of a {} and the {} of the {} is the one that we want to the {} of a {}."},
	{"emphasis", "This is **{}** and this is _{}_ and this is `{}` in a sentence that has the {} of the {} wrapped because it is long enough to wrap, with ~~{}~~ too."},
	{"link", "See [the {} plan](https://example.com/{}/{}.md) for the whole {} design, and [this {}](https://example.com/y/{}) too, then <https://example.org/{}> as well."},
	{"list", "- first {} about the {}\n- second {}, with **{}**\n  - a nested {} under the second {}\n    - deeper {} of the {}\n- third {}"},
	{"ordered", "1. open the {}\n2. read the {} header of the {}\n3. seek past the {}\n10. read the {} body of the {}"},
	{"quote", "> a quoted {} line that is long enough to wrap around at the {} width\n> and a second {} of the {}\n>\n> > nested {} quote with the {}"},
	{"fence", "Before the {}:\n\n```go\nfunc {}() int {\n\treturn {}\n}\n```\n\nAfter the fence the {} and the {}."},
	{"table", "| key | value |\n|---|---|\n| {} | {} |\n| the {} of | the {} |"},
	{"heading", "# the {} title of the {}\n\nbody text {} of the {}\n\n## second {} heading the {}"},
	{"cjk", "日本語の{}テキストは幅が二倍です。これは{}折り返されるべき長い行で{}、六十列を超えます。the {} too."},
	{"emoji", "Done ✅ {} and then 🚀 launched {}, with a 🐛 found {} along the way and fixed {}."},
	{"escapes", "an escaped \\*star\\* {} and \\_under\\_ {} and a \\[bracket\\] {} with &amp; entity {} and &copy; {}."},
	{"softbreaks", "line one has the {} of it\nline two has the {} of it\nline three the {} and the {}"},
	{"hardbreak", "line one {}  \nline two {}\\\nline three {}"},
	{"html", "text <b>{}</b> and <span>{}</span> then {}\n\n<div>\n{}\n</div>"},
}

var corpusToken = regexp.MustCompile(`\b[teao]{4}\b`)

func corpusTok(n int) string {
	l := []byte("teao")
	return string([]byte{l[(n>>6)&3], l[(n>>4)&3], l[(n>>2)&3], l[n&3]})
}

func corpusDoc(tmpl string) string {
	n := 0
	var b strings.Builder
	parts := strings.Split(tmpl, "{}")
	for i, p := range parts {
		b.WriteString(p)
		if i < len(parts)-1 {
			n++
			b.WriteString(corpusTok(n))
		}
	}
	return b.String()
}

func corpusAll() string {
	docs := make([]string, len(sourceCorpus))
	for i, d := range sourceCorpus {
		docs[i] = corpusDoc(d.tmpl)
	}
	return strings.Join(docs, "\n\n")
}

func benchReply(tb testing.TB) string {
	tb.Helper()
	b, err := os.ReadFile("testdata/bench/reply-12k.md")
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}
