package ansi

import (
	"bytes"
	"io"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

type penWriter struct {
	w        io.Writer
	p        *ansi.Parser
	style    uv.Style
	link     uv.Link
	restyle  string
	styleSet bool
	out      []byte
	sgr      [][]byte
}

func newPenWriter(w io.Writer) *penWriter {
	pw := &penWriter{w: w}
	pw.p = ansi.GetParser()
	pw.p.SetHandler(ansi.Handler{
		HandleCsi: func(cmd ansi.Cmd, params ansi.Params) {
			if cmd == 'm' {
				uv.ReadStyle(params, &pw.style)
				pw.styleSet = false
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

func (w *penWriter) Style() uv.Style { return w.style }

func (w *penWriter) Link() uv.Link { return w.link }

func (w *penWriter) closeLine(out []byte) []byte {
	if !w.style.IsZero() {
		out = append(out, ansi.ResetStyle...)
	}
	if !w.link.IsZero() {
		out = append(out, ansi.ResetHyperlink()...)
	}
	return out
}

func (w *penWriter) reopenLine(out []byte) []byte {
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

func (w *penWriter) settle() {
	for _, seq := range w.sgr {
		for _, c := range seq {
			w.p.Advance(c)
		}
	}
	w.sgr = w.sgr[:0]
}

func (w *penWriter) feed(c byte, out []byte) []byte {
	w.p.Advance(c)
	if c == '\n' {
		out = append(w.closeLine(out), '\n')
		return w.reopenLine(out)
	}
	return append(out, c)
}

func (w *penWriter) Write(b []byte) (int, error) {
	if w.p == nil {
		return len(b), nil
	}
	out := w.out[:0]
	for i := 0; i < len(b); {
		c := b[i]
		if w.p.State() != parser.GroundState {
			out = w.feed(c, out)
			i++
			continue
		}
		switch c {
		case '\n':
			w.settle()
			out = append(w.closeLine(out), '\n')
			out = w.reopenLine(out)
			i++
		case ansi.ESC:
			n, kind := scanEscape(b[i:])
			switch kind {
			case escapeSGR:
				if resetsPen(b[i : i+n]) {
					w.sgr = w.sgr[:0]
				}
				w.sgr = append(w.sgr, b[i:i+n])
				out = append(out, b[i:i+n]...)
			case escapeInert:
				out = append(out, b[i:i+n]...)
			default:
				w.settle()
				for _, c := range b[i : i+n] {
					out = w.feed(c, out)
				}
			}
			i += n
		default:
			j := i + 1
			if k := bytes.IndexAny(b[j:], "\x1b\n"); k >= 0 {
				j += k
			} else {
				j = len(b)
			}
			out = append(out, b[i:j]...)
			i = j
		}
	}
	w.settle()
	w.out = out
	if len(out) == 0 {
		return len(b), nil
	}
	if _, err := w.w.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (w *penWriter) Close() error {
	out := w.closeLine(w.out[:0])
	if w.p != nil {
		ansi.PutParser(w.p)
		w.p = nil
	}
	if len(out) == 0 {
		return nil
	}
	_, err := w.w.Write(out)
	return err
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

func wrap(s string, width int, breakpoints string) string {
	var buf bytes.Buffer
	var wrapped string
	if hasSourceMarks(s) {
		wrapped = remarkWrapped(s, ansi.Wrap(stripSourceMarks(s), width, breakpoints))
	} else {
		wrapped = ansi.Wrap(s, width, breakpoints)
	}
	w := newPenWriter(&buf)
	_, _ = io.WriteString(w, wrapped)
	out := buf.String()
	_ = w.Close()
	return out
}
