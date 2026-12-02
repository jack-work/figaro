package ansi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// MarginWriter is a Writer that applies indentation and padding around
// whatever you write to it.
type MarginWriter struct {
	iw *IndentWriter
	pw *PaddingWriter
}

// NewMarginWriter returns a new MarginWriter.
func NewMarginWriter(ctx RenderContext, w io.Writer, rules StyleBlock) *MarginWriter {
	bs := ctx.blockStack

	var indentation uint
	var margin uint
	if rules.Indent != nil {
		indentation = *rules.Indent
	}
	if rules.Margin != nil {
		margin = *rules.Margin
	}

	pad := styledText(rules.StylePrimitive, " ")
	pw := NewPaddingWriter(w, int(bs.Width(ctx)), func(_ io.Writer) {
		_, _ = io.WriteString(w, pad)
	})
	pw.padCell, pw.padTo = pad, w

	ic := " "
	if rules.IndentToken != nil {
		ic = *rules.IndentToken
	}
	indent := styledText(bs.Parent().Style.StylePrimitive, ic)
	iw := NewIndentWriter(pw, int(indentation+margin), func(_ io.Writer) {
		_, _ = io.WriteString(w, indent)
	})

	if ctx.mapping() {
		pw.traceTo(w)
		iw.traceTo(pw, func() int { return pw.read })
	}

	return &MarginWriter{
		iw: iw,
		pw: pw,
	}
}

// Write writes to the margin writer and implements [io.Writer].
func (w *MarginWriter) Write(b []byte) (int, error) {
	n, err := w.iw.Write(b)
	if err != nil {
		return 0, fmt.Errorf("glamour: error writing bytes: %w", err)
	}
	return n, nil
}

// Close closes the [MarginWriter].
func (w *MarginWriter) Close() error {
	return w.iw.Close()
}

// PaddingFunc is a function that applies padding around whatever you write to it.
type PaddingFunc = func(w io.Writer)

// PaddingWriter is a writer that applies padding around whatever you write to
// it.
type PaddingWriter struct {
	Padding int
	PadFunc PaddingFunc
	w       *lipgloss.WrapWriter
	cache   bytes.Buffer
	padCell string
	padTo   io.Writer

	read int
	pen  []ansi.Span
	sink *offsetSink
}

// NewPaddingWriter returns a new PaddingWriter.
func NewPaddingWriter(w io.Writer, padding int, padFunc PaddingFunc) *PaddingWriter {
	return &PaddingWriter{
		Padding: padding,
		PadFunc: padFunc,
		w:       lipgloss.NewWrapWriter(w),
	}
}

// Write writes to the padding writer.
func (w *PaddingWriter) Write(b []byte) (int, error) {
	w.read += len(b)
	for p := b; len(p) > 0; {
		nl := bytes.IndexByte(p, '\n')
		if nl < 0 {
			w.cache.Write(p)
			if _, err := w.w.Write(p); err != nil {
				return 0, fmt.Errorf("glamour: error writing bytes: %w", err)
			}
			break
		}
		w.cache.Write(p[:nl])
		if _, err := w.w.Write(p[:nl]); err != nil {
			return 0, fmt.Errorf("glamour: error writing bytes: %w", err)
		}
		if err := w.pad(); err != nil {
			return 0, err
		}
		if _, err := w.w.Write(p[nl : nl+1]); err != nil {
			return 0, fmt.Errorf("glamour: error writing bytes: %w", err)
		}
		p = p[nl+1:]
	}
	return len(b), nil
}

func (w *PaddingWriter) pad() error {
	linew := ansi.StringWidth(w.cache.String())
	w.cache.Reset()
	if w.Padding <= 0 || linew >= w.Padding {
		return nil
	}
	if w.padTo != nil {
		_, err := io.WriteString(w.padTo, strings.Repeat(w.padCell, w.Padding-linew))
		return err
	}
	if w.PadFunc != nil {
		for n := 0; n < w.Padding-linew; n++ {
			w.PadFunc(w.w)
		}
		return nil
	}
	if _, err := io.WriteString(w.w, strings.Repeat(" ", w.Padding-linew)); err != nil {
		return fmt.Errorf("glamour: error writing padding: %w", err)
	}
	return nil
}

// Close closes the [PaddingWriter].
func (w *PaddingWriter) Close() error {
	return w.w.Close() //nolint:wrapcheck
}

// IndentFunc is a function that applies indentation around whatever you write to
// it.
type IndentFunc = func(w io.Writer)

// IndentWriter is a writer that applies indentation around whatever you write to
// it.
type IndentWriter struct {
	Indent     int
	IndentFunc PaddingFunc
	w          io.Writer
	pw         *lipgloss.WrapWriter
	skipIndent bool

	read int
	pen  []ansi.Span
	sink *offsetSink
}

// NewIndentWriter returns a new IndentWriter.
func NewIndentWriter(w io.Writer, indent int, indentFunc IndentFunc) *IndentWriter {
	return &IndentWriter{
		Indent:     indent,
		IndentFunc: indentFunc,
		pw:         lipgloss.NewWrapWriter(w),
		w:          w,
	}
}

func (w *IndentWriter) resetPen() {
	style := w.pw.Style()
	link := w.pw.Link()
	if !style.IsZero() {
		_, _ = io.WriteString(w.w, ansi.ResetStyle)
	}
	if !link.IsZero() {
		_, _ = io.WriteString(w.w, ansi.ResetHyperlink())
	}
}

func (w *IndentWriter) restorePen() {
	style := w.pw.Style()
	link := w.pw.Link()
	if !style.IsZero() {
		_, _ = io.WriteString(w.w, style.String())
	}
	if !link.IsZero() {
		_, _ = io.WriteString(w.w, ansi.SetHyperlink(link.URL, link.Params))
	}
}

// Write writes to the indentation writer.
func (w *IndentWriter) Write(p []byte) (int, error) {
	w.read += len(p)
	for rest := p; len(rest) > 0; {
		if !w.skipIndent {
			w.resetPen()
			if w.IndentFunc != nil {
				for j := 0; j < w.Indent; j++ {
					w.IndentFunc(w.pw)
				}
			} else {
				_, err := io.WriteString(w.pw, strings.Repeat(" ", w.Indent))
				if err != nil {
					return 0, fmt.Errorf("glamour: error writing indentation: %w", err)
				}
			}

			w.skipIndent = true
			w.restorePen()
		}

		line := rest
		if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
			line = rest[:nl+1]
			w.skipIndent = false
		}
		if _, err := w.pw.Write(line); err != nil {
			return 0, fmt.Errorf("glamour: error writing bytes: %w", err)
		}
		rest = rest[len(line):]
	}

	return len(p), nil
}

// Close closes the [IndentWriter].
func (w *IndentWriter) Close() error {
	// Close the wrap writer (w.pw) before the downstream writer (w.w). w.pw
	// wraps w.w, so its Close flushes a trailing style/link reset back through
	// w.w. Closing w.w first would return its parser to the pool and nil it
	// out, turning that flush into a write on a closed writer.
	werr := w.pw.Close()

	if c, ok := w.w.(io.WriteCloser); ok {
		werr = errors.Join(werr, c.Close())
	}

	return werr
}

type offsetSink struct {
	w     io.Writer
	at    func() int
	read  int
	spans []ansi.Span
}

func (s *offsetSink) Write(p []byte) (int, error) {
	s.spans = appendSpan(s.spans, ansi.Span{Out: s.at(), In: s.read, Len: len(p)})
	s.read += len(p)
	return s.w.Write(p)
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

func positionOf(w io.Writer) func() int {
	if b, ok := w.(*bytes.Buffer); ok {
		return b.Len
	}
	return func() int { return 0 }
}

func (w *PaddingWriter) traceTo(dst io.Writer) {
	w.sink = &offsetSink{w: dst, at: positionOf(dst)}
	w.w = lipgloss.NewWrapWriter(w.sink)
	w.w.Trace(&w.pen)
}

func (w *PaddingWriter) spans() []ansi.Span {
	return lipgloss.ComposeSpans(w.sink.spans, w.pen)
}

func (w *IndentWriter) traceTo(dst io.Writer, at func() int) {
	w.sink = &offsetSink{w: dst, at: at}
	w.pw = lipgloss.NewWrapWriter(w.sink)
	w.pw.Trace(&w.pen)
}

func (w *IndentWriter) spans() []ansi.Span {
	return lipgloss.ComposeSpans(w.sink.spans, w.pen)
}

func (w *MarginWriter) spans() []ansi.Span {
	return lipgloss.ComposeSpans(w.pw.spans(), w.iw.spans())
}
