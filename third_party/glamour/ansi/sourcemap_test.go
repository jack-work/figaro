package ansi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	emoji "github.com/yuin/goldmark-emoji"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

func renderMapped(t testing.TB, in []byte, options Options) (string, []SourceRange) {
	t.Helper()
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.DefinitionList, emoji.Emoji),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	)
	ar := NewRenderer(options)
	md.SetRenderer(renderer.NewRenderer(renderer.WithNodeRenderers(util.Prioritized(ar, 1000))))
	var buf bytes.Buffer
	if err := md.Convert(in, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.String(), ar.SourceRanges()
}

type mappedDoc struct {
	name    string
	in      []byte
	options Options
}

func mappedDocs(t *testing.T) []mappedDoc {
	t.Helper()
	dark, err := os.ReadFile("../styles/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	var docs []mappedDoc
	examples, _ := filepath.Glob(examplesDir + "*.md")
	issues, _ := filepath.Glob(issuesDir + "*.md")
	for _, f := range append(examples, issues...) {
		in, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		style := dark
		if s, err := os.ReadFile(strings.TrimSuffix(f, ".md") + ".style"); err == nil {
			style = s
		}
		for _, w := range []int{20, 40, 80} {
			o := Options{WordWrap: w}
			if err := json.Unmarshal(style, &o.Styles); err != nil {
				t.Fatal(err)
			}
			tw := true
			o.TableWrap = &tw
			docs = append(docs, mappedDoc{filepath.Base(f), in, o})
		}
	}
	return docs
}

func TestSourceOffsetsLeaveTheRenderUnchanged(t *testing.T) {
	for _, d := range mappedDocs(t) {
		plain, _ := renderMapped(t, d.in, d.options)
		d.options.SourceOffsets = true
		mapped, _ := renderMapped(t, d.in, d.options)
		if mapped != plain {
			t.Fatalf("%s w%d: the offsets changed the render\nwant %q\ngot  %q", d.name, d.options.WordWrap, plain, mapped)
		}
	}
}

func TestEveryMappedRuneIsItsSourceRune(t *testing.T) {
	mapped := 0
	for _, d := range mappedDocs(t) {
		d.options.SourceOffsets = true
		out, ranges := renderMapped(t, d.in, d.options)
		for _, p := range visible(runeMapOf(out, ranges)) {
			if p.src < 0 {
				continue
			}
			got, _ := utf8.DecodeRune(d.in[p.src:])
			if got != p.r {
				t.Errorf("%s w%d: %q at %d maps to %d, which holds %q", d.name, d.options.WordWrap, p.r, p.at, p.src, got)
				break
			}
			mapped++
		}
	}
	if mapped == 0 {
		t.Fatal("nothing mapped")
	}
}
