package ansi

import (
	"bytes"
	"io"
	"math/rand"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var penPieces = []string{
	"plain words ", "\n", "\x1b[1m", "\x1b[38;5;252m", "\x1b[m", "\x1b[0m", "\x1b[4;3m",
	ansi.SetHyperlink("https://example.com/a", "id=1"), ansi.ResetHyperlink(),
	"日本語", "😀 ", "e\u0301", "\t", "│ ", "\x1b[48;2;1;2;3m", "\x1b[2J", "\x1b]0;title\x07",
	"\x1b[0;1m", "\x1b[;4m", "\x1b[01m", "\x1b[00m", "\x1b[?25h", "\x1b(B", "\x1b[4:3m", "\x1b[0:1m",
	"\x1b]8;;https://example.com/b\x1b\\", "\x1b]8;;\x1b\\", "\x1b[38:2::1:2:3m", "\x1b[ q", "\x1b7", "\x1b[1;",
}

func penInput(r *rand.Rand) string {
	var b strings.Builder
	for n := r.Intn(40); n >= 0; n-- {
		b.WriteString(penPieces[r.Intn(len(penPieces))])
	}
	return b.String()
}

func writeChunked(w io.WriteCloser, s string, r *rand.Rand) {
	for len(s) > 0 {
		n := 1 + r.Intn(len(s))
		_, _ = io.WriteString(w, s[:n])
		s = s[n:]
	}
	_ = w.Close()
}

func TestThePenWriterWritesWhatLipglossWrapWriterWrites(t *testing.T) {
	for seed := int64(0); seed < 5000; seed++ {
		in := penInput(rand.New(rand.NewSource(seed)))
		var want, got bytes.Buffer
		writeChunked(lipgloss.NewWrapWriter(&want), in, rand.New(rand.NewSource(seed+1)))
		writeChunked(newPenWriter(&got), in, rand.New(rand.NewSource(seed+2)))
		if want.String() != got.String() {
			t.Fatalf("seed %d: input %q\nwant %q\ngot  %q", seed, in, want.String(), got.String())
		}
	}
}

func TestWrapIsLipglossWrap(t *testing.T) {
	for seed := int64(0); seed < 5000; seed++ {
		r := rand.New(rand.NewSource(seed))
		in := penInput(r)
		width := 1 + r.Intn(30)
		if want, got := lipgloss.Wrap(in, width, " ,.;-+|"), wrap(in, width, " ,.;-+|"); want != got {
			t.Fatalf("seed %d width %d: input %q\nwant %q\ngot  %q", seed, width, in, want, got)
		}
	}
}

func benchStyledBlock(b *testing.B) string {
	b.Helper()
	var s strings.Builder
	cell := styledText(StylePrimitive{Color: stringPtr("252")}, " ")
	word := styledText(StylePrimitive{Color: stringPtr("252"), Bold: boolPtr(true)}, "factotum")
	for line := 0; line < 200; line++ {
		for k := 0; k < 6; k++ {
			s.WriteString("largo al ")
			s.WriteString(word)
			s.WriteString(" della città, ")
		}
		s.WriteString(strings.Repeat(cell, 40))
		s.WriteString("\n")
	}
	return s.String()
}

func BenchmarkWrapWriter(b *testing.B) {
	in := []byte(benchStyledBlock(b))
	for _, c := range []struct {
		name string
		open func(io.Writer) io.WriteCloser
	}{
		{"lipgloss", func(w io.Writer) io.WriteCloser { return lipgloss.NewWrapWriter(w) }},
		{"pen", func(w io.Writer) io.WriteCloser { return newPenWriter(w) }},
	} {
		b.Run(c.name, func(b *testing.B) {
			var buf bytes.Buffer
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for range b.N {
				buf.Reset()
				w := c.open(&buf)
				_, _ = w.Write(in)
				_ = w.Close()
			}
		})
	}
}

func stringPtr(s string) *string { return &s }

func boolPtr(b bool) *bool { return &b }
