package ansi

import (
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var tracePieces = []string{
	"word ", "longerword", " ", "  ", "\n", "\t", "a-b", "x.y,z", "日本語", "😀", "e\u0301",
	"\x1b[1m", "\x1b[m", "\x1b[38;5;252m", "\x1b]8;;https://example.com\x07", "\x1b]8;;\x07",
	"\u00a0", "supercalifragilistic", "-", "|", "+",
}

func TestWrapTraceAccountsForEveryByte(t *testing.T) {
	for seed := int64(0); seed < 5000; seed++ {
		r := rand.New(rand.NewSource(seed))
		var b strings.Builder
		for n := r.Intn(30); n >= 0; n-- {
			b.WriteString(tracePieces[r.Intn(len(tracePieces))])
		}
		in := b.String()
		limit := 1 + r.Intn(20)
		bp := []string{"", " ,.;-+|"}[r.Intn(2)]
		want := Wrap(in, limit, bp)
		out, spans := WrapTrace(in, limit, bp)
		if out != want {
			t.Fatalf("seed %d: WrapTrace drew %q, Wrap drew %q", seed, out, want)
		}
		covered := make([]bool, len(out))
		used := make([]bool, len(in))
		lastIn := -1
		for _, s := range spans {
			if out[s.Out:s.Out+s.Len] != in[s.In:s.In+s.Len] {
				t.Fatalf("seed %d: span %+v copies %q from %q", seed, s, out[s.Out:s.Out+s.Len], in[s.In:s.In+s.Len])
			}
			if s.In < lastIn {
				t.Fatalf("seed %d: spans go back in the input", seed)
			}
			lastIn = s.In + s.Len
			for k := range s.Len {
				covered[s.Out+k] = true
				used[s.In+k] = true
			}
		}
		for k, c := range covered {
			if !c && out[k] != '\n' {
				t.Fatalf("seed %d: %q at %d of %q came from nowhere", seed, out[k], k, out)
			}
		}
		for k := 0; k < len(in); {
			rr, n := utf8.DecodeRuneInString(in[k:])
			if !used[k] && !unicode.IsSpace(rr) {
				t.Fatalf("seed %d: %q at %d of %q went nowhere", seed, rr, k, in)
			}
			k += n
		}
	}
}
