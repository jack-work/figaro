package render

import (
	"fmt"
	"testing"
)

var benchWidths = []int{60, 80, 120, 200}

// BenchmarkRenderMessage renders one message, uncached, as the pager does
// on a width change: the source-map corpus and a real 12 KB reply.
func BenchmarkRenderMessage(b *testing.B) {
	for _, doc := range []struct{ name, md string }{{"corpus", corpusAll()}, {"reply12k", benchReply(b)}} {
		for _, w := range benchWidths {
			b.Run(fmt.Sprintf("%s/w%d", doc.name, w), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(doc.md)))
				for range b.N {
					_ = proseUncached(doc.md, w)
				}
			})
		}
	}
}
