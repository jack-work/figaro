package cli

import (
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

const numbersCorpusBlock = "# Heading one\n\nA paragraph with `inline code`, **strong**, *emphasis*, a [link](https://example.com/some/long/path/that/wraps) and enough ordinary words to wrap across several terminal rows at every width the benchmark visits, including a few wide runes: 漢字かな.\n\n> A block quote that also runs long enough to wrap at the narrow widths and carries `code` inside it.\n\n1. first numbered item with a few words\n2. second item with `code` and more words after it\n   - nested bullet that wraps when the width is small enough to force it\n3. third item\n\n| name | value | note |\n|------|-------|------|\n| alpha | 1 | the first row of a table |\n| beta | 22 | the second row of a table |\n\n```go\nfunc main() {\n\tfmt.Println(\"hello, world\")\n}\n```\n\n"

func numbersNodes(kb int) []livedoc.Node {
	if kb == 0 {
		return []livedoc.Node{{Type: livedoc.NodeProse, Markdown: "A short reply with `code` and a [link](https://example.com)."}}
	}
	return []livedoc.Node{{Type: livedoc.NodeProse, Markdown: strings.Repeat(numbersCorpusBlock, kb*1024/len(numbersCorpusBlock)+1)[:kb*1024]}}
}

func numbersTranscript(window, kb int) *transcript {
	client := aria.NewClient()
	client.SetClosedLimit(window + 10)
	nodes := numbersNodes(kb)
	parts := make([]aria.TurnPart, window)
	for i := range parts {
		parts[i] = aria.TurnPart{Turn: aria.Turn{ID: uint64(i + 1), Sealed: true, Nodes: nodes}}
	}
	client.Apply(aria.Page{Parts: parts}, aria.Notify)
	tr := newTranscript(io.Discard, 100, 40, &ariaView{settings: &renderSettings{}}, client, "benchmark", time.Unix(0, 0))
	tr.enter()
	tr.stopFollowing()
	tr.from = aria.Anchor{}
	tr.invalidateWindow()
	tr.buildIndex()
	tr.offset = tr.index.total / 2
	return tr
}

func BenchmarkRenderOneMessage(b *testing.B) {
	for _, kb := range []int{2, 12} {
		for _, w := range []int{60, 80, 120, 200} {
			b.Run(fmt.Sprintf("%dKB/w%d", kb, w), func(b *testing.B) {
				client := aria.NewClient()
				tr := newTranscript(io.Discard, w, 40, &ariaView{settings: &renderSettings{}}, client, "benchmark", time.Unix(0, 0))
				m := aria.Message{Turn: 1, Role: livedoc.RoleOutput, Nodes: numbersNodes(kb)}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					tr.renderMsg(m, nil)
				}
			})
		}
	}
}

func BenchmarkRebuildWindow(b *testing.B) {
	for _, shape := range []string{"fresh", "alternate"} {
		for _, window := range []int{50, 200, 800} {
			b.Run(fmt.Sprintf("%s/2KBx%d", shape, window), func(b *testing.B) {
				tr := numbersTranscript(window, 2)
				b.ReportAllocs()
				b.ResetTimer()
				for i := range b.N {
					w := 100 + i%2
					if shape == "fresh" {
						w = 61 + (i*7)%80
					}
					tr.resize(w, 40)
					b.StopTimer()
					tr.completeRows()
					b.StartTimer()
				}
			})
		}
	}
}

func TestWidthStashHeapOfA400TurnTranscript(t *testing.T) {
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	tr := numbersTranscript(400, 2)
	tr.completeRows()
	base := heap()
	t.Logf("400 turns x 2KB at the first width, 0 other widths: %d KB heap", base/1024)
	var prev uint64 = base
	for i, w := range []int{90, 80, 70, 60} {
		tr.resize(w, 40)
		tr.completeRows()
		got := heap()
		t.Logf("after resizing to %d (%d other widths kept): %d KB heap, +%d KB over the previous step, %d KB over the first width", w, len(tr.stashedWidths()), got/1024, (int64(got)-int64(prev))/1024, (int64(got)-int64(base))/1024)
		prev = got
		_ = i
	}
	if n := len(tr.stashedWidths()); n > otherWidthsKept {
		t.Fatalf("%d other widths kept, cap is %d", n, otherWidthsKept)
	}
	runtime.KeepAlive(tr)
}
