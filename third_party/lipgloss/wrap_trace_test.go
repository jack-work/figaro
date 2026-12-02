package lipgloss

import (
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestWrapTraceAccountsForEveryByte(t *testing.T) {
	for seed := int64(0); seed < 3000; seed++ {
		r := rand.New(rand.NewSource(seed))
		in := wrapInput(r)
		width := 1 + r.Intn(20)
		bp := []string{"", " ,.;-+|"}[r.Intn(2)]
		want := Wrap(in, width, bp)
		out, spans := WrapTrace(in, width, bp)
		if out != want {
			t.Fatalf("seed %d: WrapTrace drew %q, Wrap drew %q", seed, out, want)
		}
		covered := make([]bool, len(out))
		used := make([]bool, len(in))
		for _, s := range spans {
			if out[s.Out:s.Out+s.Len] != in[s.In:s.In+s.Len] {
				t.Fatalf("seed %d: span %+v copies %q from %q", seed, s, out[s.Out:s.Out+s.Len], in[s.In:s.In+s.Len])
			}
			for k := range s.Len {
				covered[s.Out+k] = true
				used[s.In+k] = true
			}
		}
		for k := 0; k < len(out); k++ {
			if covered[k] {
				continue
			}
			if out[k] == '\n' {
				continue
			}
			if out[k] != 0x1b {
				t.Fatalf("seed %d: %q at %d of %q came from nowhere", seed, out[k], k, out)
			}
			for k < len(out) && !covered[k] && out[k] != '\n' {
				k++
			}
			k--
		}
		for k := 0; k < len(in); {
			rr, n := utf8.DecodeRuneInString(in[k:])
			if !used[k] && !unicode.IsSpace(rr) {
				t.Fatalf("seed %d: %q at %d of %q went nowhere", seed, rr, k, strings.ToValidUTF8(in, "?"))
			}
			k += n
		}
	}
}
