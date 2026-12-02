package cli

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

func resizeBenchNodes(kb int) []livedoc.Node {
	block := "## Notes\n\nA paragraph with `inline code`, **emphasis**, a [link](https://example.com/some/long/path) and enough words to wrap across several terminal rows at every width the benchmark visits.\n\n- first item with a few words\n- second item with `code` and more words after it\n- third item\n\n```go\nfunc main() { fmt.Println(\"hello\") }\n```\n\n"
	if kb == 0 {
		return []livedoc.Node{{Type: livedoc.NodeProse, Markdown: "A short reply with `code` and a [link](https://example.com)."}}
	}
	return []livedoc.Node{{Type: livedoc.NodeProse, Markdown: strings.Repeat(block, kb*1024/len(block)+1)[:kb*1024]}}
}

func resizeBenchTranscript(window, kb int) *transcript {
	client := aria.NewClient()
	client.SetClosedLimit(window + 10)
	nodes := resizeBenchNodes(kb)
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

func BenchmarkResizeRebuild(b *testing.B) {
	for _, shape := range []string{"fresh", "alternate"} {
		for _, until := range []string{"settled", "complete"} {
			for _, c := range []struct{ window, kb int }{{50, 12}, {200, 2}, {800, 0}} {
				b.Run(fmt.Sprintf("%s/%s/%dKBx%d", shape, until, c.kb, c.window), func(b *testing.B) {
					tr := resizeBenchTranscript(c.window, c.kb)
					b.ReportAllocs()
					b.ResetTimer()
					for i := range b.N {
						w := 100 + i%2
						if shape == "fresh" {
							w = 61 + (i*7)%80
						}
						tr.resize(w, 40)
						if until == "complete" {
							tr.completeRows()
						} else {
							b.StopTimer()
							tr.completeRows()
							b.StartTimer()
						}
					}
					b.StopTimer()
					rows, held := tr.heldWindow()
					b.ReportMetric(float64(held), "msgs")
					b.ReportMetric(float64(rows), "rows")
				})
			}
		}
	}
}
