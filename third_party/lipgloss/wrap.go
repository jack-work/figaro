package lipgloss

import (
	"bytes"
	"io"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

// Wrap wraps the given string to the given width, preserving ANSI styles and links.
func Wrap(s string, width int, breakpoints string) string {
	var buf bytes.Buffer
	s = ansi.Wrap(s, width, breakpoints)
	w := NewWrapWriter(&buf)
	defer w.Close() //nolint:errcheck
	_, _ = io.WriteString(w, s)
	return buf.String()
}

// WrapTrace is [Wrap] that also reports which parts of the result are
// copies of s: the spans cover every copied byte, in order. Bytes of the
// result outside every span were inserted (a newline at a break, or the
// style and link resets and restores around a newline); bytes of s outside
// every span are whitespace dropped at a break.
func WrapTrace(s string, width int, breakpoints string) (string, []ansi.Span) {
	var buf bytes.Buffer
	wrapped, breaks := ansi.WrapTrace(s, width, breakpoints)
	var pens []ansi.Span
	w := NewWrapWriter(&buf)
	w.Trace(&pens)
	_, _ = io.WriteString(w, wrapped)
	out := buf.String()
	_ = w.Close()
	return out, ComposeSpans(pens, breaks)
}

// ComposeSpans maps outer spans (from b to a) through inner spans (from a
// to s), giving spans from b to s.
func ComposeSpans(outer, inner []ansi.Span) []ansi.Span {
	var out []ansi.Span
	k := 0
	for _, o := range outer {
		for k < len(inner) && inner[k].Out+inner[k].Len <= o.In {
			k++
		}
		for j := k; j < len(inner) && inner[j].Out < o.In+o.Len; j++ {
			from := max(o.In, inner[j].Out)
			to := min(o.In+o.Len, inner[j].Out+inner[j].Len)
			if from >= to {
				continue
			}
			out = appendSpan(out, ansi.Span{
				Out: o.Out + from - o.In,
				In:  inner[j].In + from - inner[j].Out,
				Len: to - from,
			})
		}
	}
	return out
}

func appendSpan(spans []ansi.Span, s ansi.Span) []ansi.Span {
	if s.Len == 0 {
		return spans
	}
	if k := len(spans) - 1; k >= 0 {
		last := &spans[k]
		if last.Out+last.Len == s.Out && last.In+last.Len == s.In {
			last.Len += s.Len
			return spans
		}
	}
	return append(spans, s)
}

// WrapWriter is a writer that writes to a buffer and keeps track of the
// current pen style and link state for the purpose of wrapping with newlines.
//
// When it encounters a newline, it resets the style and link, writes the
// newline, and then reapplies the style and link to the next line.
type WrapWriter struct {
	w        io.Writer
	p        *ansi.Parser
	style    uv.Style
	link     uv.Link
	restyle  string
	styleSet bool
	out      []byte
	sgr      [][]byte
	trace    *[]ansi.Span
	read     int
	written  int
}

// Trace makes the writer append to spans, for every byte it copies from its
// input, where in its output that byte went, counting from the first write.
func (w *WrapWriter) Trace(spans *[]ansi.Span) {
	w.trace = spans
}

func (w *WrapWriter) copied(out, in, n int) {
	if w.trace != nil {
		*w.trace = appendSpan(*w.trace, ansi.Span{Out: w.written + out, In: w.read + in, Len: n})
	}
}

// NewWrapWriter returns a new [WrapWriter].
func NewWrapWriter(w io.Writer) *WrapWriter {
	pw := &WrapWriter{w: w}
	pw.p = ansi.GetParser()
	handleCsi := func(cmd ansi.Cmd, params ansi.Params) {
		if cmd == 'm' {
			uv.ReadStyle(params, &pw.style)
			pw.styleSet = false
		}
	}
	handleOsc := func(cmd int, data []byte) {
		if cmd == 8 {
			uv.ReadLink(data, &pw.link)
		}
	}
	pw.p.SetHandler(ansi.Handler{
		HandleCsi: handleCsi,
		HandleOsc: handleOsc,
	})
	return pw
}

// Style returns the current pen style.
func (w *WrapWriter) Style() uv.Style {
	return w.style
}

// Link returns the current pen link.
func (w *WrapWriter) Link() uv.Link {
	return w.link
}

// Write writes to the buffer.
func (w *WrapWriter) Write(p []byte) (int, error) {
	if w.p == nil {
		// The writer has been closed and its parser returned to the pool.
		// Writing after close can happen during out-of-order teardown of
		// nested writer chains; treat it as a no-op rather than panicking.
		return len(p), nil
	}
	out := w.out[:0]
	for i := 0; i < len(p); {
		c := p[i]
		if w.p.State() != parser.GroundState {
			out = w.feed(c, out, i)
			i++
			continue
		}
		switch c {
		case '\n':
			w.settle()
			out = w.newline(out, i)
			i++
		case ansi.ESC:
			n, kind := scanEscape(p[i:])
			switch kind {
			case escapeSGR:
				if resetsPen(p[i : i+n]) {
					w.sgr = w.sgr[:0]
				}
				w.sgr = append(w.sgr, p[i:i+n])
				w.copied(len(out), i, n)
				out = append(out, p[i:i+n]...)
			case escapeInert:
				w.copied(len(out), i, n)
				out = append(out, p[i:i+n]...)
			default:
				w.settle()
				for k, c := range p[i : i+n] {
					out = w.feed(c, out, i+k)
				}
			}
			i += n
		default:
			j := i + 1
			if k := bytes.IndexAny(p[j:], "\x1b\n"); k >= 0 {
				j += k
			} else {
				j = len(p)
			}
			w.copied(len(out), i, j-i)
			out = append(out, p[i:j]...)
			i = j
		}
	}
	w.settle()
	w.out = out
	w.read += len(p)
	w.written += len(out)
	if len(out) == 0 {
		return len(p), nil
	}
	if _, err := w.w.Write(out); err != nil {
		return 0, err //nolint:wrapcheck
	}
	return len(p), nil
}

func (w *WrapWriter) settle() {
	for _, seq := range w.sgr {
		for _, c := range seq {
			w.p.Advance(c)
		}
	}
	w.sgr = w.sgr[:0]
}

func (w *WrapWriter) feed(c byte, out []byte, in int) []byte {
	w.p.Advance(c)
	if c == '\n' {
		return w.newline(out, in)
	}
	w.copied(len(out), in, 1)
	return append(out, c)
}

func (w *WrapWriter) newline(out []byte, in int) []byte {
	if !w.style.IsZero() {
		out = append(out, ansi.ResetStyle...)
	}
	if !w.link.IsZero() {
		out = append(out, ansi.ResetHyperlink()...)
	}
	w.copied(len(out), in, 1)
	out = append(out, '\n')
	if !w.link.IsZero() {
		out = append(out, ansi.SetHyperlink(w.link.URL, w.link.Params)...)
	}
	if !w.style.IsZero() {
		if !w.styleSet {
			w.restyle, w.styleSet = w.style.String(), true
		}
		out = append(out, w.restyle...)
	}
	return out
}

const (
	escapeParsed = iota
	escapeSGR
	escapeInert
)

func scanEscape(b []byte) (int, int) {
	if len(b) < 2 {
		return len(b), escapeParsed
	}
	switch b[1] {
	case '[':
		i := 2
		for i < len(b) && b[i] >= 0x30 && b[i] <= 0x3f {
			i++
		}
		params := i
		for i < len(b) && b[i] >= 0x20 && b[i] <= 0x2f {
			i++
		}
		if i >= len(b) || b[i] < 0x40 || b[i] > 0x7e {
			return min(i+1, len(b)), escapeParsed
		}
		if b[i] == 'm' && params == i && (i == 2 || b[2] < 0x3c) {
			return i + 1, escapeSGR
		}
		return i + 1, escapeInert
	case ']', 'P', 'X', '^', '_':
		for i := 2; i < len(b); i++ {
			if b[i] == 0x07 {
				return i + 1, escapeParsed
			}
			if b[i] == ansi.ESC && i+1 < len(b) && b[i+1] == '\\' {
				return i + 2, escapeParsed
			}
		}
		return len(b), escapeParsed
	}
	i := 1
	for i < len(b) && b[i] >= 0x20 && b[i] <= 0x2f {
		i++
	}
	if i < len(b) && b[i] >= 0x30 && b[i] <= 0x7e {
		return i + 1, escapeInert
	}
	return min(i+1, len(b)), escapeParsed
}

func resetsPen(seq []byte) bool {
	for _, c := range seq[2 : len(seq)-1] {
		switch c {
		case '0':
		case ';', ':':
			return true
		default:
			return false
		}
	}
	return true
}

// Close closes the writer, resets the style and link if necessary, and releases
// its parser. Calling it is performance critical, but forgetting it does not
// cause safety issues or leaks.
func (w *WrapWriter) Close() error {
	if !w.style.IsZero() {
		_, _ = w.w.Write([]byte(ansi.ResetStyle))
	}
	if !w.link.IsZero() {
		_, _ = w.w.Write([]byte(ansi.ResetHyperlink()))
	}
	if w.p != nil {
		ansi.PutParser(w.p)
		w.p = nil
	}
	return nil
}
