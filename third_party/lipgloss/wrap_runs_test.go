package lipgloss

import (
	"bytes"
	"io"
	"math/rand"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

type byteWrapWriter struct {
	w     io.Writer
	p     *ansi.Parser
	style uv.Style
	link  uv.Link
}

func newByteWrapWriter(w io.Writer) *byteWrapWriter {
	pw := &byteWrapWriter{w: w, p: ansi.NewParser()}
	pw.p.SetHandler(ansi.Handler{
		HandleCsi: func(cmd ansi.Cmd, params ansi.Params) {
			if cmd == 'm' {
				uv.ReadStyle(params, &pw.style)
			}
		},
		HandleOsc: func(cmd int, data []byte) {
			if cmd == 8 {
				uv.ReadLink(data, &pw.link)
			}
		},
	})
	return pw
}

func (w *byteWrapWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		w.p.Advance(b)
		if b == '\n' {
			if !w.style.IsZero() {
				_, _ = w.w.Write([]byte(ansi.ResetStyle))
			}
			if !w.link.IsZero() {
				_, _ = w.w.Write([]byte(ansi.ResetHyperlink()))
			}
		}
		_, _ = w.w.Write([]byte{b})
		if b == '\n' {
			if !w.link.IsZero() {
				_, _ = w.w.Write([]byte(ansi.SetHyperlink(w.link.URL, w.link.Params)))
			}
			if !w.style.IsZero() {
				_, _ = w.w.Write([]byte(w.style.String()))
			}
		}
	}
	return len(p), nil
}

func (w *byteWrapWriter) Close() error {
	if !w.style.IsZero() {
		_, _ = w.w.Write([]byte(ansi.ResetStyle))
	}
	if !w.link.IsZero() {
		_, _ = w.w.Write([]byte(ansi.ResetHyperlink()))
	}
	return nil
}

var wrapPieces = []string{
	"plain words ", "\n", "\x1b[1m", "\x1b[38;5;252m", "\x1b[m", "\x1b[0m", "\x1b[4;3m",
	ansi.SetHyperlink("https://example.com/a", "id=1"), ansi.ResetHyperlink(),
	"日本語", "😀 ", "e\u0301", "\t", "│ ", "\x1b[48;2;1;2;3m", "\x1b[2J", "\x1b]0;title\x07",
	"\x1b[0;1m", "\x1b[;4m", "\x1b[01m", "\x1b[00m", "\x1b[?25h", "\x1b(B", "\x1b[4:3m", "\x1b[0:1m",
	"\x1b]8;;https://example.com/b\x1b\\", "\x1b]8;;\x1b\\", "\x1b[38:2::1:2:3m", "\x1b[ q", "\x1b7", "\x1b[1;",
}

func wrapInput(r *rand.Rand) string {
	var b strings.Builder
	for n := r.Intn(40); n >= 0; n-- {
		b.WriteString(wrapPieces[r.Intn(len(wrapPieces))])
	}
	return b.String()
}

func writeInChunks(w io.WriteCloser, s string, r *rand.Rand) {
	for len(s) > 0 {
		n := 1 + r.Intn(len(s))
		_, _ = io.WriteString(w, s[:n])
		s = s[n:]
	}
	_ = w.Close()
}

func TestWrapWriterWritesWhatTheByteAtATimeWriterWrote(t *testing.T) {
	for seed := int64(0); seed < 5000; seed++ {
		in := wrapInput(rand.New(rand.NewSource(seed)))
		var want, got bytes.Buffer
		writeInChunks(newByteWrapWriter(&want), in, rand.New(rand.NewSource(seed+1)))
		writeInChunks(NewWrapWriter(&got), in, rand.New(rand.NewSource(seed+2)))
		if want.String() != got.String() {
			t.Fatalf("seed %d: input %q\nwant %q\ngot  %q", seed, in, want.String(), got.String())
		}
	}
}

func benchStyledBlock() []byte {
	var s strings.Builder
	cell := "\x1b[38;5;252m \x1b[m"
	word := "\x1b[38;5;252;1mfactotum\x1b[m"
	for line := 0; line < 200; line++ {
		for k := 0; k < 6; k++ {
			s.WriteString("largo al " + word + " della città, ")
		}
		s.WriteString(strings.Repeat(cell, 40))
		s.WriteString("\n")
	}
	return []byte(s.String())
}

func BenchmarkWrapWriter(b *testing.B) {
	in := benchStyledBlock()
	for _, c := range []struct {
		name string
		open func(io.Writer) io.WriteCloser
	}{
		{"bytes", func(w io.Writer) io.WriteCloser { return newByteWrapWriter(w) }},
		{"runs", func(w io.Writer) io.WriteCloser { return NewWrapWriter(w) }},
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
