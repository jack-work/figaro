package render

import (
	"strings"

	aria "github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/quote"
	fig "github.com/jack-work/figaro/internal/render"
)

const (
	BlockChrome  = -2
	BlockInquiry = -1
)

type Row struct {
	Text   string
	Block  int
	Mark   string
	Meta   int
	Reply  int
	Gutter string
	Chrome bool
	Spine  SpineSlot
	More   []Spot
	Sender string
}

type SpineKind uint8

const (
	SpineNone SpineKind = iota
	SpineAnchor
	SpineLink
	SpineRow
	SpineCont
)

type SpineSlot struct {
	Kind  SpineKind
	Col   int
	Tail  bool
	Glyph string
}

type Adornment struct {
	Suffix     string
	SuffixMore []Spot
	Gutter     string
	GutterLast bool
	Head       SpineSlot
	HeadGlyph  string
	Rows       []Row
	Tail       string
}

func (a Adornment) empty() bool {
	return a.Suffix == "" && a.Gutter == "" && len(a.Rows) == 0 && a.Head.Kind == SpineNone
}

type Composer struct {
	View NodeView

	Header      func(role string) string
	Rule        func() string
	InputHeader func(seg aria.InquirySegment) (string, []Spot)
	HeadMore    func(n livedoc.Node) []Spot
	Mark        func(block int, n livedoc.Node) string

	Expanded func(block int) bool

	Adorn func(block int, n livedoc.Node, deltas map[string]livedoc.FormDelta, w int) Adornment

	Quote func(m quote.Mention, w int, expanded bool) []string

	Tick int

	Memo func(block int, n livedoc.Node, state BlockState, draw func() []Row) []Row
}

type BlockState struct {
	Expanded bool
	Adorned  bool
}

type expandable interface {
	RenderExpanded(n livedoc.Node, width, tick int, expanded bool) []string
}

func (c Composer) Message(m aria.Message, w int) []Row {
	if w <= 0 {
		w = 80
	}
	var adorn Adornment
	if c.Adorn != nil && strings.TrimSpace(m.Inquiry) != "" {
		adorn = c.Adorn(BlockInquiry, livedoc.Node{}, m.FormDeltas, w)
	}
	rows := c.Inquiry(m.Inquiry, m.InquirySegments, w, adorn)
	if len(rows) > 0 {
		for _, r := range adorn.Rows {
			r.Block, r.Text = BlockInquiry, clip(r.Text, w)
			rows = append(rows, r)
		}
	}
	body := c.Nodes(m.Nodes, w)
	if len(body) == 0 {
		return rows
	}
	seam := len(rows) > 0
	if seam {
		if c.Rule != nil {
			rule := clip(c.Rule(), w)
			if len(adorn.Rows) > 0 && adorn.Tail != "" {
				rule = OverlayColumn(rule, 0, adorn.Tail)
			} else {
				rows = append(rows, chrome(""))
			}
			rows = append(rows, chrome(rule))
		}
		if h := c.head(m.Role); h != "" {
			rows = append(rows, chrome(clip(h, w)), chrome(""))
		}
	}
	return append(rows, body...)
}

func (c Composer) Nodes(nodes []livedoc.Node, w int) []Row {
	if w <= 0 {
		w = 80
	}
	var rows []Row
	for k, n := range nodes {
		if n.Type != livedoc.NodeTool && strings.TrimSpace(n.Markdown) == "" {
			continue
		}
		if len(rows) > 0 {
			rows = append(rows, chrome(""))
		}
		rows = append(rows, c.block(n, w, k)...)
	}
	return rows
}

func (c Composer) block(n livedoc.Node, w, k int) []Row {
	state := BlockState{}
	if _, ok := c.View.(expandable); ok {
		state.Expanded = c.Expanded == nil || c.Expanded(k)
	}
	var adorn Adornment
	if c.Adorn != nil {
		adorn = c.Adorn(k, n, n.FormDeltas, w)
		state.Adorned = len(adorn.Rows) > 0
	}
	draw := func() []Row {
		var rows []Row
		for _, l := range c.render(n, w, k) {
			rows = append(rows, Row{Text: clip(l, w), Block: k})
		}
		if len(rows) > 0 && c.HeadMore != nil {
			rows[0].More = c.HeadMore(n)
		}
		if len(rows) > 0 && n.Type == livedoc.NodeSteering {
			rows[0].Sender = n.Sender
		}
		if len(rows) > 0 {
			if c.Mark != nil {
				rows[0].Mark = c.Mark(k, n)
			}
			if !adorn.empty() {
				at := 0
				if adorn.GutterLast {
					at = len(rows) - 1
				}
				rows[at].Gutter = adorn.Gutter
				rows[at].Text = OverlayGutter(rows[at].Text, adorn.Gutter, w)
				if adorn.Head.Kind != SpineNone {
					rows[0].Spine = adorn.Head
					rows[0].Text = OverlayColumn(rows[0].Text, adorn.Head.Col, adorn.HeadGlyph)
				}
			}
		}
		for _, r := range adorn.Rows {
			r.Block, r.Text = k, clip(r.Text, w)
			rows = append(rows, r)
		}
		return rows
	}
	if c.Memo != nil {
		return c.Memo(k, n, state, draw)
	}
	return draw()
}

func (c Composer) render(n livedoc.Node, w, block int) []string {
	if v, ok := c.View.(expandable); ok {
		return v.RenderExpanded(n, w, c.Tick, c.Expanded == nil || c.Expanded(block))
	}
	return c.View.Render(n, w, c.Tick)
}

func (c Composer) Inquiry(inquiry string, segments []aria.InquirySegment, w int, adorn Adornment) []Row {
	if strings.TrimSpace(inquiry) == "" {
		return nil
	}
	if len(segments) == 0 {
		segments = []aria.InquirySegment{{Text: inquiry}}
	}
	var rows []Row
	for k, seg := range segments {
		if k > 0 {
			rows = append(rows, chrome(""))
		}
		h := c.head(livedoc.RoleInput)
		var more []Spot
		if c.InputHeader != nil {
			h, more = c.InputHeader(seg)
		}
		if h != "" {
			if k == 0 && adorn.Suffix != "" {
				at := Width(h) + 1
				h += " " + adorn.Suffix
				for _, s := range adorn.SuffixMore {
					more = append(more, Spot{Col: at + s.Col, Text: s.Text})
				}
			}
			head := chrome(clip(h, w))
			head.More, head.Sender = more, seg.Sender
			if k == 0 {
				head.Text = OverlayGutter(head.Text, adorn.Gutter, w)
				head.Gutter = adorn.Gutter
			}
			rows = append(rows, head)
		}
		first := len(rows)
		rows = append(rows, c.quoted(seg.Text, w)...)
		if k == 0 && c.Mark != nil && len(rows) > first {
			rows[first].Mark = c.Mark(BlockInquiry, livedoc.Node{})
		}
	}
	return rows
}

func (c Composer) quoted(text string, w int) []Row {
	if c.Quote == nil {
		return prose(text, w, BlockInquiry)
	}
	m, rest, ok := quote.Mentioned(text)
	if !ok {
		return prose(text, w, BlockInquiry)
	}
	var rows []Row
	for _, line := range c.Quote(m, w, c.Expanded != nil && c.Expanded(BlockInquiry)) {
		rows = append(rows, Row{Text: clip(line, w), Block: BlockInquiry})
	}
	if strings.TrimSpace(rest) == "" {
		return rows
	}
	if len(rows) > 0 {
		rows = append(rows, Row{Block: BlockInquiry})
	}
	return append(rows, prose(rest, w, BlockInquiry)...)
}

func (c Composer) head(role string) string {
	if c.Header == nil {
		return ""
	}
	return c.Header(role)
}

func chrome(s string) Row { return Row{Text: s, Block: BlockChrome} }

func prose(text string, w, block int) []Row {
	var rows []Row
	for _, l := range fig.Prose(text, w) {
		rows = append(rows, Row{Text: clip(l, w), Block: block})
	}
	return rows
}

func Painted(rows []Row, w int, more bool) []string {
	if !more {
		return Text(rows)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, Annotate(r.Text, r.More, r.Mark, r.Gutter, w))
	}
	return out
}

func Text(rows []Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Text)
	}
	return out
}
