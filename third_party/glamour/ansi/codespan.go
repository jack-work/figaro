package ansi

import "io"

// A CodeSpanElement is used to render codespan.
type CodeSpanElement struct {
	Text  string
	Style StylePrimitive

	textMap runeMap
}

// Render renders a CodeSpanElement.
func (e *CodeSpanElement) Render(w io.Writer, ctx RenderContext) error {
	m := chromeMap(e.Style.Prefix)
	m.append(e.textMap)
	m.append(chromeMap(e.Style.Suffix))
	ctx.renderMapped(w, e.Style, e.Style.Prefix+e.Text+e.Style.Suffix, m)
	return nil
}
