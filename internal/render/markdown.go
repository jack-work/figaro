package render

import (
	"bytes"
	"reflect"
	"strconv"
	"strings"

	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/jack-work/figaro/internal/term"
	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const (
	itemMark        = "\u2060"
	paragraphMark   = "\u2063"
	quoteMark       = "\u2064"
	listMarkerCells = 3
	quoteBar        = "│ "
	heldHyphen      = "\u2011"
)

var layoutMarks = strings.NewReplacer(itemMark, "", paragraphMark, "", quoteMark, "")

func stripLayoutMarks(row string) string {
	for _, mark := range []string{itemMark, paragraphMark, quoteMark} {
		for at := strings.Index(row, mark); at >= 0; at = strings.Index(row, mark) {
			from, to := at, at+len(mark)
			if open := strings.LastIndex(row[:at], "\x1b["); open >= 0 && isSGR(row[open:at]) &&
				strings.HasPrefix(row[to:], "\x1b[m") {
				from, to = open, to+len("\x1b[m")
			}
			row = row[:from] + row[to:]
		}
	}
	return row
}

func isSGR(seq string) bool {
	return len(seq) >= 3 && seq[len(seq)-1] == 'm' && strings.Trim(seq[2:len(seq)-1], "0123456789;") == ""
}

type markdownRenderer struct {
	md     goldmark.Markdown
	ansi   *ansi.ANSIRenderer
	marker xansi.Style
	width  int
}

func newMarkdownRenderer(width int) *markdownRenderer {
	return newRenderer(width, false)
}

func newRenderer(width int, sourceOffsets bool) *markdownRenderer {
	st := styles.DarkStyleConfig
	if !term.Enabled() {
		dropColors(reflect.ValueOf(&st).Elem())
	}
	indent := uint(listMarkerCells)
	st.List.StyleBlock.Indent = &indent
	st.List.LevelIndent = listMarkerCells
	st.Item.BlockPrefix = itemMark
	st.Task.Ticked = itemMark
	st.Task.Unticked = itemMark
	st.Paragraph.Suffix = paragraphMark
	quoteIndent := uint(len([]rune(quoteBar)))
	st.BlockQuote.Indent = &quoteIndent
	quoteToken := quoteMark
	st.BlockQuote.IndentToken = &quoteToken
	tableWrap := true
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.DefinitionList),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	)
	ar := ansi.NewRenderer(ansi.Options{WordWrap: max(width+2, 1), TableWrap: &tableWrap, Styles: st, PreserveNewLines: true, SourceOffsets: sourceOffsets})
	md.SetRenderer(renderer.NewRenderer(renderer.WithNodeRenderers(util.Prioritized(ar, 1000))))
	var marker xansi.Style
	if c := st.Document.Color; c != nil {
		marker = marker.ForegroundColor(lipgloss.Color(*c))
	}
	return &markdownRenderer{md: md, ansi: ar, marker: marker, width: width}
}

func dropColors(v reflect.Value) {
	if v.Kind() != reflect.Struct {
		return
	}
	for i := range v.NumField() {
		f := v.Field(i)
		switch v.Type().Field(i).Name {
		case "Color", "BackgroundColor", "Chroma":
			f.Set(reflect.Zero(f.Type()))
		default:
			dropColors(f)
		}
	}
}

func (r *markdownRenderer) Render(md string) (string, error) {
	source := r.holdHyphens([]byte(layoutMarks.Replace(md)))
	doc := r.md.Parser().Parse(text.NewReader(source))
	softBreaksAsSpaces(doc, source)
	layout := layOutLists(doc)
	var buf bytes.Buffer
	if err := r.md.Renderer().Render(&buf, source, doc); err != nil {
		return "", err
	}
	return layout.apply(buf.String(), r.marker, r.width), nil
}

func (r *markdownRenderer) renderSource(stripped []byte) ([]srcRow, []byte, error) {
	source := r.holdHyphens(stripped)
	doc := r.md.Parser().Parse(text.NewReader(source))
	softBreaksAsSpaces(doc, source)
	layout := layOutLists(doc)
	var buf bytes.Buffer
	if err := r.md.Renderer().Render(&buf, source, doc); err != nil {
		return nil, nil, err
	}
	return layout.applyRows(sourceRows(buf.String(), r.ansi.SourceRanges()), r.marker, r.width), source, nil
}

func (r *markdownRenderer) holdHyphens(source []byte) []byte {
	if !bytes.Contains(source, []byte("-")) {
		return source
	}
	doc := r.md.Parser().Parse(text.NewReader(source))
	held := make([]bool, len(source))
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if !entering {
			return gast.WalkContinue, nil
		}
		switch n.Kind() {
		case gast.KindParagraph, gast.KindTextBlock, gast.KindHeading:
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				for k := seg.Start; k < seg.Stop; k++ {
					held[k] = true
				}
			}
		case gast.KindAutoLink:
			label := n.(*gast.AutoLink).Label(source)
			at := cap(source) - cap(label)
			for k := at; k >= 0 && k < at+urlPathStart(label) && k < len(held); k++ {
				held[k] = false
			}
		}
		return gast.WalkContinue, nil
	})
	out := make([]byte, 0, len(source)+16)
	for k, b := range source {
		if b == '-' && held[k] {
			out = append(out, heldHyphen...)
			continue
		}
		out = append(out, b)
	}
	return out
}

func urlPathStart(url []byte) int {
	host := 0
	if i := bytes.Index(url, []byte("://")); i >= 0 {
		host = i + 3
	}
	if i := bytes.IndexByte(url[host:], '/'); i >= 0 {
		return host + i
	}
	return len(url)
}

type listLayout struct {
	markers []string
	keepGap []bool
}

func layOutLists(doc gast.Node) listLayout {
	var items []*gast.ListItem
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if item, ok := n.(*gast.ListItem); ok && entering {
			items = append(items, item)
		}
		return gast.WalkContinue, nil
	})
	var l listLayout
	for _, item := range items {
		l.markers = append(l.markers, itemMarker(item))
		hoistParagraphs(item)
	}
	for _, item := range items {
		if list, ok := item.Parent().(*gast.List); ok {
			list.Marker = '-'
		}
	}
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if n.Kind() == gast.KindParagraph && entering {
			l.keepGap = append(l.keepGap, !endsItemText(n))
		}
		return gast.WalkContinue, nil
	})
	return l
}

func itemMarker(item *gast.ListItem) string {
	if text := item.FirstChild(); text != nil {
		if box, ok := text.FirstChild().(*east.TaskCheckBox); ok {
			if box.IsChecked {
				return "[x]"
			}
			return "[ ]"
		}
	}
	list, ok := item.Parent().(*gast.List)
	if !ok || !list.IsOrdered() {
		return "•"
	}
	n := list.Start
	for s := item.PreviousSibling(); s != nil; s = s.PreviousSibling() {
		n++
	}
	return strconv.Itoa(n) + string(list.Marker)
}

func hoistParagraphs(item *gast.ListItem) {
	for c := item.FirstChild(); c != nil; {
		next := c.NextSibling()
		if k := c.Kind(); k != gast.KindTextBlock && k != gast.KindParagraph {
			c = next
			continue
		}
		follows := c.PreviousSibling() != nil
		p := gast.NewParagraph()
		p.SetLines(c.Lines())
		for in := c.FirstChild(); in != nil; {
			after := in.NextSibling()
			p.AppendChild(p, in)
			in = after
		}
		if box, ok := p.FirstChild().(*east.TaskCheckBox); ok {
			holder := gast.NewTextBlock()
			holder.AppendChild(holder, box)
			item.InsertBefore(item, c, holder)
		}
		wrapper := gast.NewTextBlock()
		if follows {
			wrapper.AppendChild(wrapper, gast.NewTextBlock())
		}
		wrapper.AppendChild(wrapper, p)
		item.ReplaceChild(item, c, wrapper)
		c = next
	}
}

func endsItemText(p gast.Node) bool {
	wrapper := p.Parent()
	if wrapper == nil || wrapper.Kind() != gast.KindTextBlock || wrapper.Parent() == nil ||
		wrapper.Parent().Kind() != gast.KindListItem {
		return false
	}
	next := wrapper.NextSibling()
	return next == nil || next.Kind() == gast.KindList
}

func (l listLayout) apply(out string, marker xansi.Style, width int) string {
	rows := l.applyRows(sourceRows(out, nil), marker, width)
	kept := make([]string, len(rows))
	for i, r := range rows {
		kept[i] = r.s
	}
	return strings.Join(kept, "\n")
}

func (l listLayout) applyRows(rows []srcRow, marker xansi.Style, width int) []srcRow {
	rows = settleQuoteCloses(rows)
	kept := rows[:0]
	item, para := 0, 0
	for _, row := range rows {
		gapEnds := false
		for n := strings.Count(row.s, paragraphMark); n > 0; n-- {
			if para < len(l.keepGap) && !l.keepGap[para] {
				gapEnds = true
			}
			para++
		}
		if barred := drawQuoteBars(row.s); barred != row.s {
			row = row.replaced(barred)
			row = row.to(xansi.Truncate(row.s, max(width, 1), ""))
		}
		if gapEnds && onlyRules(layoutMarks.Replace(row.s)) {
			continue
		}
		if n := strings.Count(row.s, itemMark); n > 0 && item < len(l.markers) {
			row = row.to(placeMarker(row.s, l.markers[item], marker))
			item += n
		}
		row = row.dropping(stripLayoutMarks(row.s))
		kept = append(kept, row.replaced(strings.ReplaceAll(row.s, heldHyphen, "-")))
	}
	return kept
}

func placeMarker(row, marker string, style xansi.Style) string {
	at := strings.Index(row, itemMark)
	col := xansi.StringWidth(row[:at])
	label := marker + " "
	from := max(col-xansi.StringWidth(label), 0)
	return xansi.Truncate(row, from, "") + style.Styled(label) + xansi.TruncateLeft(row, col, "")
}

func onlyRules(row string) bool {
	return strings.Trim(StripEscapes(row), " │") == ""
}

func drawQuoteBars(row string) string {
	if !strings.Contains(row, quoteMark) {
		return row
	}
	bar := []rune(quoteBar)
	var b strings.Builder
	n := 0
	for {
		at := strings.Index(row, quoteMark)
		if at < 0 {
			break
		}
		b.WriteString(row[:at])
		b.WriteRune(bar[n%len(bar)])
		n++
		row = row[at+len(quoteMark):]
	}
	b.WriteString(row)
	return b.String()
}

func quoteDepth(row string) int {
	return strings.Count(row, quoteMark) / len([]rune(quoteBar))
}

func blankQuoted(row string) bool {
	return quoteDepth(row) > 0 && visiblyBlank(layoutMarks.Replace(row))
}

func settleQuoteCloses(rows []srcRow) []srcRow {
	kept := rows[:0]
	for i, row := range rows {
		if blankQuoted(row.s) && (len(kept) == 0 || quoteDepth(kept[len(kept)-1].s) < quoteDepth(row.s)) && i+1 < len(rows) {
			rows[i+1] = rows[i+1].to(quotedBlankAt(row.s, 0) + rows[i+1].s)
			continue
		}
		kept = append(kept, row)
	}
	rows = kept
	for i, row := range rows {
		if !blankQuoted(row.s) {
			continue
		}
		next := 0
		for _, below := range rows[i+1:] {
			if !blankQuoted(below.s) {
				next = quoteDepth(below.s)
				break
			}
		}
		if next < quoteDepth(row.s) {
			rows[i] = row.to(quotedBlankAt(row.s, next))
		}
	}
	return rows
}

func quotedBlankAt(row string, depth int) string {
	marks := strings.Repeat(paragraphMark, strings.Count(row, paragraphMark)) +
		strings.Repeat(itemMark, strings.Count(row, itemMark))
	if depth == 0 {
		return marks
	}
	cut, seen := 0, 0
	for seen < depth*len([]rune(quoteBar)) {
		at := strings.Index(row[cut:], quoteMark)
		if at < 0 {
			break
		}
		cut += at + len(quoteMark)
		seen++
	}
	return row[:cut] + "\x1b[m" + marks
}

func softBreaksAsSpaces(doc gast.Node, source []byte) {
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		t, ok := n.(*gast.Text)
		if !entering || !ok || !t.SoftLineBreak() || t.HardLineBreak() {
			return gast.WalkContinue, nil
		}
		end := t.Segment.Stop
		for end < len(source) && (source[end] == ' ' || source[end] == '\t') {
			end++
		}
		if end < len(source) && (source[end] == '\n' || source[end] == '\r') {
			source[end] = ' '
			t.Segment = t.Segment.WithStop(end + 1)
			t.SetSoftLineBreak(false)
		}
		return gast.WalkContinue, nil
	})
}
