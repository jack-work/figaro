package aria

import (
	"maps"
	"reflect"
	"sync"
	"sync/atomic"

	wire "github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/livedoc"
)

type Server struct {
	mu     sync.Mutex
	cache  *TurnCache
	last   atomic.Uint64
	open   *openTurn
	subs   map[int]func(Page)
	nextID int

	baseTurn uint64
	base     uint64

	announced map[string]livedoc.FormDelta
}

type openTurn struct {
	id     uint64
	from   uint64
	prefix []livedoc.Node
	suffix []livedoc.Node
	ver    int
}

func (o *openTurn) count() int { return len(o.prefix) + len(o.suffix) }

func (o *openTurn) at(i int) livedoc.Node {
	if i < len(o.prefix) {
		return o.prefix[i]
	}
	return o.suffix[i-len(o.prefix)]
}

func (o *openTurn) nodes() []livedoc.Node {
	out := make([]livedoc.Node, 0, o.count())
	out = append(out, o.prefix...)
	return append(out, o.suffix...)
}

func NewServer() *Server {
	return &Server{subs: map[int]func(Page){}, cache: NewTurnCache(nil)}
}

func (s *Server) BindCache(node string, shared *ComposedCache) {
	s.mu.Lock()
	s.cache.bind(node, shared)
	s.mu.Unlock()
}

func (s *Server) LastTurn() uint64 {
	return s.last.Load()
}

func (s *Server) Turns() []Turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overlayOpen(s.cache.Slice(0, s.cache.Len()-1), true)
}

func (s *Server) HasOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open != nil
}

func (s *Server) Restore(turns []Turn) {
	s.mu.Lock()
	s.cache.ReplaceAll(turns)
	s.last.Store(s.cache.LastID())
	s.open = nil
	s.mu.Unlock()
}

func (s *Server) AdoptIfEmpty(turns []Turn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache.Len() > 0 || s.open != nil || len(turns) == 0 {
		return false
	}
	s.cache.ReplaceAll(turns)
	s.last.Store(s.cache.LastID())
	return true
}

func (s *Server) OpenTurn(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache.Len() == 0 || s.cache.LastID() != id {
		s.cache.Append(Turn{ID: id})
		s.last.Store(s.cache.LastID())
	}
	if s.baseTurn != id {
		s.baseTurn = id
		s.base = uint64(len(s.cache.Tail().Nodes))
	}
	s.open = &openTurn{id: id, from: s.base}
}

func (s *Server) Update(prefix, suffix []livedoc.Node, stable int) {
	s.mu.Lock()
	if s.open == nil {
		s.mu.Unlock()
		return
	}
	total := len(prefix) + len(suffix)
	if stable > s.open.count() {
		stable = s.open.count()
	}
	if stable > total {
		stable = total
	}
	if stable < 0 {
		stable = 0
	}
	var deltas []NodeDelta
	prior := s.open.count()
	for i := stable; i < total; i++ {
		var n livedoc.Node
		if i < len(prefix) {
			n = prefix[i]
		} else {
			n = suffix[i-len(prefix)]
		}
		id := s.open.from + uint64(i)
		if i < prior {
			if d := delta(id, s.open.at(i), n); !d.Empty() {
				deltas = append(deltas, d)
			}
			continue
		}
		deltas = append(deltas, fullSet(id, n))
	}
	s.open.prefix, s.open.suffix = prefix, suffix
	if len(deltas) == 0 {
		s.mu.Unlock()
		return
	}
	v := s.open.ver
	s.open.ver++
	inquiry, segments := "", []InquirySegment(nil)
	if v == 0 {
		inquiry, segments = s.inquiryOfLocked(s.open.id)
	}
	frame := Page{Parts: []TurnPart{{
		Turn: Turn{ID: s.open.id, Inquiry: inquiry, InquirySegments: segments,
			Live: &Live{From: s.open.from, V: v, Nodes: deltas}},
		From: s.open.from,
	}}}
	subs := s.subsLocked()
	s.mu.Unlock()
	deliver(subs, frame)
}

func (s *Server) Close() {
	s.mu.Lock()
	if s.open == nil {
		s.mu.Unlock()
		return
	}
	tl := s.cache.Tail()
	tl.Nodes = append(tl.Nodes[:s.open.from:s.open.from], s.open.nodes()...)
	s.cache.TailMutated()
	lastV := s.open.ver - 1
	if lastV < 0 {
		lastV = 0
	}
	id, from := s.open.id, s.open.from
	s.open = nil
	inquiry, segments := s.inquiryOfLocked(id)
	frame := Page{Parts: []TurnPart{{
		Turn: Turn{ID: id, Inquiry: inquiry, InquirySegments: segments,
			Live: &Live{From: from, V: lastV}},
		From: from,
	}}}
	subs := s.subsLocked()
	s.mu.Unlock()
	deliver(subs, frame)
}

func (s *Server) StampTail(fill func(tail *Turn, prev []Turn)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tl := s.cache.Tail()
	if tl == nil || fill == nil {
		return
	}
	var prev []Turn
	if n := s.cache.Len(); n >= 2 {
		prev = s.cache.Slice(n-2, n-2)
	}
	fill(tl, prev)
}

func (s *Server) Seal(lts []uint64) {
	s.mu.Lock()
	tl := s.cache.Tail()
	if tl == nil {
		s.mu.Unlock()
		return
	}
	if tl.Sealed {
		s.mu.Unlock()
		return
	}
	tl.Sealed = true
	if len(lts) > 0 {
		tl.LTs = lts
	}
	s.cache.TailMutated()
	sealed := *tl
	sealed.FormDeltas = unannounced(sealed.FormDeltas, s.announced)
	s.announced = nil
	subs := s.subsLocked()
	s.mu.Unlock()
	deliver(subs, Page{Parts: []TurnPart{{Turn: sealed}}})
}

func (s *Server) Abandon() {
	s.mu.Lock()
	s.open = nil
	s.mu.Unlock()
}

func (s *Server) Commit(t Turn) {
	s.mu.Lock()
	s.cache.Append(t)
	s.last.Store(s.cache.LastID())
	subs := s.subsLocked()
	s.mu.Unlock()
	deliver(subs, Page{Parts: []TurnPart{{Turn: t}}})
}

func (s *Server) Subscribe(push func(Page)) (cancel func()) {
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	s.subs[id] = push
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}

func (s *Server) Read(at Anchor, budget int) Page {
	return s.page(at, Anchor{}, Forward, budget)
}

func (s *Server) ReadUntil(at, until Anchor, budget int) Page {
	return s.page(at, until, Forward, budget)
}

func (s *Server) ReadBefore(at, floor Anchor, budget int) Page {
	return s.page(at, floor, Backward, budget)
}

func (s *Server) page(at, bound Anchor, dir Direction, budget int) Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.cache.Len()
	if n == 0 && s.open == nil {
		return Page{}
	}
	lo, hi := s.cache.ChunkFor(at, dir, budget)
	bottom, top := 0, n-1
	if dir == Backward && !bound.Zero() {
		if fi := s.cache.FloorIndex(bound); fi <= hi {
			bottom = fi
			if lo < bottom {
				lo = bottom
			}
		}
	}
	if dir == Forward && !bound.Zero() {
		if ci := s.cache.FloorIndex(bound); ci+1 < top {
			top = max(ci+1, lo)
			hi = min(hi, top)
		}
	}
	for {
		turns := s.overlayOpen(s.cache.Slice(lo, hi), hi >= n-1)
		var p Page
		if dir == Backward {
			p = PaginateBefore(turns, at, bound, budget)
		} else {
			p = paginate(turns, at, dir, budget, bound)
			if !bound.Zero() && len(p.Parts) == 0 {
				return p
			}
		}
		covered := lo == 0 && hi >= n-1
		if covered {
			return p
		}
		touchLo := lo > bottom && len(p.Parts) > 0 && p.Parts[0].ID == turns[0].ID
		touchHi := hi < top && len(p.Parts) > 0 && p.Parts[len(p.Parts)-1].ID == turns[len(turns)-1].ID
		if !touchLo && !touchHi {
			if lo > 0 {
				p.More.Before = true
			}
			if hi < n-1 {
				p.More.After = true
			}
			return p
		}
		span := hi - lo + 1
		if touchLo {
			lo -= span
			if lo < bottom {
				lo = bottom
			}
		}
		if touchHi {
			hi += span
			if hi > top {
				hi = top
			}
		}
	}
}

func (s *Server) overlayOpen(window []Turn, includesTail bool) []Turn {
	out := append([]Turn(nil), window...)
	if s.open == nil || !includesTail {
		return out
	}
	i := len(out) - 1
	if i < 0 || out[i].ID != s.open.id {
		out = append(out, Turn{ID: s.open.id})
		i = len(out) - 1
	}
	t := out[i]
	t.Nodes = append(append([]livedoc.Node(nil), t.Nodes[:s.open.from]...), s.open.nodes()...)
	v := s.open.ver - 1
	if v < 0 {
		v = 0
	}
	t.Sealed = false
	t.Live = &Live{From: s.open.from, V: v}
	out[i] = t
	return out
}

func (s *Server) subsLocked() []func(Page) {
	out := make([]func(Page), 0, len(s.subs))
	for _, f := range s.subs {
		out = append(out, f)
	}
	return out
}

func deliver(subs []func(Page), p Page) {
	for _, push := range subs {
		push(p)
	}
}

func delta(id uint64, old, n livedoc.Node) NodeDelta {
	d := NodeDelta{ID: id}
	set := map[string]any{}
	var unset []string
	patch := map[string]livedoc.Delta{}
	scalar := func(field, ov, nv string) {
		if nv == ov {
			return
		}
		if nv == "" {
			unset = append(unset, field)
		} else {
			set[field] = nv
		}
	}
	scalarInt := func(field string, ov, nv int64) {
		if ov == nv {
			return
		}
		if nv == 0 {
			unset = append(unset, field)
			return
		}
		set[field] = nv
	}
	streamed := func(field, ov, nv string) {
		switch {
		case nv == ov:
		case nv == "":
			unset = append(unset, field)
		case ov == "":
			set[field] = nv
		default:
			if dl, ok := livedoc.Diff(ov, nv); ok {
				patch[field] = dl
			} else {
				set[field] = nv
			}
		}
	}
	if n.Type != old.Type {
		set["type"] = string(n.Type)
	}
	scalar("role", old.Role, n.Role)
	scalar("name", old.Name, n.Name)
	scalar("summary", old.Summary, n.Summary)
	scalar("label", old.Label, n.Label)
	scalar("head_arg", old.HeadArg, n.HeadArg)
	scalar("body_arg", old.BodyArg, n.BodyArg)
	if old.Diff != n.Diff {
		if n.Diff {
			set["diff"] = true
		} else {
			unset = append(unset, "diff")
		}
	}
	scalar("sender", old.Sender, n.Sender)
	scalar("sender_name", old.SenderName, n.SenderName)
	scalar("status", old.Status, n.Status)
	scalar("tool_call_id", old.ToolCallID, n.ToolCallID)
	scalarInt("opened_at", old.OpenedAt, n.OpenedAt)
	scalarInt("started_at", old.StartedAt, n.StartedAt)
	scalarInt("finished_at", old.FinishedAt, n.FinishedAt)
	scalarInt("at", old.At, n.At)
	scalarInt("output_base", int64(old.OutputBase), int64(n.OutputBase))
	streamed("markdown", old.Markdown, n.Markdown)
	streamed("output", old.Output, n.Output)
	streamed("input", old.Input, n.Input)
	if !reflect.DeepEqual(old.Args, n.Args) {
		if n.Args == nil {
			unset = append(unset, "args")
		} else {
			set["args"] = n.Args
		}
	}
	if !reflect.DeepEqual(old.LTs, n.LTs) && n.LTs != nil {
		set["lts"] = n.LTs
	}
	if !reflect.DeepEqual(old.Src, n.Src) && n.Src != nil {
		set["src"] = n.Src
	}
	if len(set) > 0 {
		d.Set = set
	}
	d.Unset = unset
	if len(patch) > 0 {
		d.Patch = patch
	}
	return d
}

func fullSet(id uint64, n livedoc.Node) NodeDelta {
	set := map[string]any{"type": string(n.Type)}
	str := func(k, v string) {
		if v != "" {
			set[k] = v
		}
	}
	str("role", n.Role)
	str("name", n.Name)
	str("summary", n.Summary)
	str("label", n.Label)
	str("head_arg", n.HeadArg)
	str("body_arg", n.BodyArg)
	if n.Diff {
		set["diff"] = true
	}
	str("status", n.Status)
	str("tool_call_id", n.ToolCallID)
	str("markdown", n.Markdown)
	str("sender", n.Sender)
	str("sender_name", n.SenderName)
	str("output", n.Output)
	str("input", n.Input)
	if n.Args != nil {
		set["args"] = n.Args
	}
	if n.OutputBase != 0 {
		set["output_base"] = n.OutputBase
	}
	if n.OpenedAt != 0 {
		set["opened_at"] = n.OpenedAt
	}
	if n.StartedAt != 0 {
		set["started_at"] = n.StartedAt
	}
	if n.FinishedAt != 0 {
		set["finished_at"] = n.FinishedAt
	}
	if n.LTs != nil {
		set["lts"] = n.LTs
	}
	if n.Src != nil {
		set["src"] = n.Src
	}
	if n.At != 0 {
		set["at"] = n.At
	}
	if n.FormDeltas != nil {
		set["formDeltas"] = n.FormDeltas
	}
	return NodeDelta{ID: id, Set: set}
}

func (s *Server) OpenInquiry(id uint64, inquiry string, deltas map[string]livedoc.FormDelta, segments ...InquirySegment) {
	s.mu.Lock()
	if s.cache.Len() == 0 || s.cache.LastID() != id {
		s.cache.Append(Turn{ID: id})
		s.last.Store(s.cache.LastID())
	}
	tl := s.cache.Tail()
	tl.Inquiry = inquiry
	tl.InquirySegments = segments
	forkedFrom := wire.ForkedFromOf(deltas)
	if len(deltas) > 0 {
		tl.FormDeltas = maps.Clone(deltas)
		tl.ForkedFrom = forkedFrom
	}
	s.announced = deltas
	s.cache.TailMutated()
	from := uint64(len(tl.Nodes))
	subs := s.subsLocked()
	s.mu.Unlock()
	deliver(subs, Page{Parts: []TurnPart{{
		Turn:        Turn{ID: id, Inquiry: inquiry, InquirySegments: segments, FormDeltas: deltas, ForkedFrom: forkedFrom},
		From:        from,
		ClippedHead: from > 0,
	}}})
}

func (s *Server) TailNodeLT() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	tl := s.cache.Tail()
	if tl == nil {
		return 0
	}
	return PriorBoundaryOf(*tl)
}

func PriorBoundaryOf(t Turn) uint64 {
	var from uint64
	for _, n := range t.Nodes {
		for _, src := range n.Src {
			from = max(from, src.LT)
		}
	}
	if from == 0 && len(t.LTs) > 0 {
		from = t.LTs[0]
	}
	return from
}

func (s *Server) inquiryOfLocked(id uint64) (string, []InquirySegment) {
	if tl := s.cache.Tail(); tl != nil && tl.ID == id {
		return tl.Inquiry, tl.InquirySegments
	}
	return "", nil
}

func (s *Server) ReleaseCache() {
	s.mu.Lock()
	s.cache.Release()
	s.mu.Unlock()
}

func (s *Server) TailBracket() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	tl := s.cache.Tail()
	if tl == nil || len(tl.LTs) < 2 {
		return 0
	}
	return tl.LTs[1]
}

func (s *Server) AdoptBelow(src *Server, base uint64) (from uint64, ok bool) {
	if src == nil || src == s {
		return 0, false
	}
	src.mu.Lock()
	keys, pinned, from, ok := src.cache.prefixBelow(base)
	src.mu.Unlock()
	if !ok {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open != nil || !s.cache.adopt(keys, pinned) {
		return 0, false
	}
	return from, true
}

func (s *Server) ReopenTail() (from uint64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open != nil {
		return 0, false
	}
	return s.cache.reopenTail()
}

func (s *Server) AppendSealed(turns []Turn) {
	s.mu.Lock()
	s.cache.appendSealed(turns)
	s.mu.Unlock()
}

func unannounced(deltas, announced map[string]livedoc.FormDelta) map[string]livedoc.FormDelta {
	if len(announced) == 0 || len(deltas) == 0 {
		return deltas
	}
	if reflect.DeepEqual(deltas, announced) {
		return nil
	}
	return deltas
}
