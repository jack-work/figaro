package cli

import (
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

// BenchmarkTranscriptResizeMarkdown rebuilds a window of real markdown
// messages at a width it has not seen, as a resize drag does: every op is a
// new width, so the prose cache does not answer.
func BenchmarkTranscriptResizeMarkdown(b *testing.B) {
	for _, messages := range []int{50, 200, 800} {
		b.Run(fmt.Sprintf("%d", messages), func(b *testing.B) {
			client := aria.NewClient()
			client.SetClosedLimit(transcriptTailLimit)
			committed := make([]aria.TurnPart, messages)
			for i := range committed {
				committed[i] = aria.TurnPart{Turn: aria.Turn{ID: uint64(i + 1), Sealed: true,
					Nodes: []livedoc.Node{{Type: livedoc.NodeProse, Markdown: resizeBenchDoc(i)}}}}
			}
			client.Apply(aria.Page{Parts: committed}, aria.Notify)
			tr := newTranscript(io.Discard, 100, 40, &ariaView{settings: &renderSettings{}}, client, "benchmark", time.Unix(0, 0))
			tr.enter()
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				tr.resize(60+i%141, 40)
			}
		})
	}
}

var resizeBenchDocs = []string{
	"## Findings\n\nThe retry loop backs off **exponentially**, but the `jitter` is applied before the [cap](https://example.com/a/b) rather than after, so a long tail of clients stampede on the ninth retry.",
	"- first point about the thing in the list\n- second point, with **weight** and more words\n  - a nested point under the second one",
	"```go\nfunc a() int {\n\treturn 1\n}\n```\n\nAfter the fence, a sentence that wraps across the width of the pane at least once.",
	"> a quoted line that is long enough to wrap around at the width\n> and a second line of the quote",
	"| key | value |\n|---|---|\n| head_chars | 480 |\n| tail | the rest of the row |",
	"Plain prose: largo al factotum della città, largo, a paragraph long enough to wrap two or three times at eighty columns and more at sixty.",
}

func resizeBenchDoc(i int) string {
	return fmt.Sprintf("Message %d.\n\n%s", i, resizeBenchDocs[i%len(resizeBenchDocs)])
}
