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

func renderWith(t testing.TB, in []byte, options Options) string {
	t.Helper()
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.DefinitionList, emoji.Emoji),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	)
	md.SetRenderer(renderer.NewRenderer(renderer.WithNodeRenderers(util.Prioritized(NewRenderer(options), 1000))))
	var buf bytes.Buffer
	if err := md.Convert(in, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

type markedDoc struct {
	name    string
	in      []byte
	options Options
}

func markedDocs(t *testing.T) []markedDoc {
	t.Helper()
	var docs []markedDoc
	dark, err := os.ReadFile("../styles/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string, in []byte, style []byte, width int) {
		o := Options{WordWrap: width}
		if err := json.Unmarshal(style, &o.Styles); err != nil {
			t.Fatal(err)
		}
		tw := true
		o.TableWrap = &tw
		docs = append(docs, markedDoc{name, in, o})
	}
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
			add(filepath.Base(f), in, style, w)
		}
	}
	return docs
}

func checkMarkedRows(source []byte, out string) (mapped, trips int) {
	for _, line := range strings.Split(out, "\n") {
		active, pos := false, 0
		for i := 0; i < len(line); {
			if line[i] == 0x1b {
				i += escapeLength(line[i:])
				continue
			}
			if off, n := ReadSourceMark(line[i:]); n > 0 {
				active, pos = off >= 0, off
				i += n
				continue
			}
			r, n := utf8.DecodeRuneInString(line[i:])
			i += n
			if !active {
				continue
			}
			got := utf8.RuneError
			if pos < len(source) {
				got, _ = utf8.DecodeRune(source[pos:])
			}
			if got != r {
				active = false
				trips++
				continue
			}
			mapped++
			pos += n
		}
	}
	return mapped, trips
}

func TestSourceOffsetsLeaveTheRenderUnchanged(t *testing.T) {
	for _, d := range markedDocs(t) {
		plain := renderWith(t, d.in, d.options)
		d.options.SourceOffsets = true
		marked := renderWith(t, d.in, d.options)
		if got := stripSourceMarks(marked); got != plain {
			t.Fatalf("%s w%d: marks changed the render\nwant %q\ngot  %q", d.name, d.options.WordWrap, plain, got)
		}
	}
}

func TestOutsideTablesEveryMarkLandsOnItsSourceRune(t *testing.T) {
	total := 0
	for _, d := range markedDocs(t) {
		d.options.SourceOffsets = true
		mapped, trips := checkMarkedRows(d.in, renderWith(t, d.in, d.options))
		total += mapped
		if trips > 0 && !bytes.Contains(d.in, []byte("|")) {
			t.Errorf("%s w%d: %d cells left their source rune", d.name, d.options.WordWrap, trips)
		}
	}
	if total == 0 {
		t.Fatal("no cell carries a source offset")
	}
}
