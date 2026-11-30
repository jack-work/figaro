package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/mattn/go-runewidth"
)

// formMirror is a client's own copy of an aria's form, kept live by the server's
// patches.
type formMirror struct {
	mu          sync.Mutex
	snap        form.Snapshot
	incarnation uint64
	version     uint64
	gaps        int
	// schema is non-zero once a peer sent an envelope version we cannot read:
	// the mirror has stopped tracking.
	schema int

	failureShown string
}

type formApply int

const (
	formApplied formApply = iota
	// formResync: a delta was missed; re-read the snapshot.
	formResync
	// formIncompatible: the peer speaks a shape we do not.
	formIncompatible
)

func (m *formMirror) reset(snap form.Snapshot, incarnation, version uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if incarnation < m.incarnation || incarnation == m.incarnation && version < m.version {
		return
	}
	m.snap, m.incarnation, m.version = snap, incarnation, version
}

func (m *formMirror) apply(d rpc.FormDelta) formApply {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case d.Schema != rpc.FormDeltaSchema:
		m.schema = d.Schema
		return formIncompatible
	case d.Incarnation < m.incarnation:
		return formApplied
	case d.Incarnation > m.incarnation:
		m.gaps++
		return formResync
	case d.Version <= m.version:
		return formApplied
	case d.Version != m.version+1:
		m.gaps++
		return formResync
	}
	m.snap = m.snap.Apply(d.Patch)
	m.version = d.Version
	return formApplied
}

func (m *formMirror) state() (form.Snapshot, uint64, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap, m.version, m.gaps
}

func (m *formMirror) Shown() form.Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap
}

func (m *formMirror) Version() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.version
}

// The expansion set is keyed by path, so a row keeps its state across a reorder.
type formNode struct {
	path     string
	label    string
	value    json.RawMessage
	children []*formNode
	depth    int
	branch   bool
	count    int

	node      form.Node
	stamp     form.Stamp
	kidsStamp form.Stamp
	kidsBuilt bool
	row       string
	rowWidth  int
	width     int

	guided   bool
	guide    string
	cont     string
	pad      int
	open     bool
	rowGuide string
	rowPad   int
	rowOpen  bool
	rowPeek  string
	counted  bool
	countTxt string
	rowCount string
	peek     string
	title    string
	rowTitle string
	rowBadge int
	badge    int
	badgeEnd int
	rowSum   bool
	summary  bool
	aside    *formNode
	tail     int
}

func (n *formNode) name() string {
	if n.title != "" {
		return n.title
	}
	return n.label
}

func (n *formNode) leaf() bool { return !n.branch && len(n.children) == 0 }

func (n *formNode) countKey() string {
	if n.counted {
		return "c" + n.countTxt
	}
	return ""
}

func (n *formNode) sizeText() string {
	if n.counted {
		return n.countTxt
	}
	return fmt.Sprintf(" (%d)", n.size())
}

func (n *formNode) size() int {
	if n.branch {
		return n.count
	}
	return len(n.children)
}

func (n *formNode) take(fn form.Node) {
	st := fn.Stamp()
	if n.node.Valid() && n.stamp == st {
		n.node = fn
		return
	}
	n.node, n.stamp = fn, st
	n.branch = fn.Branch()
	n.rowWidth = 0
	if n.branch {
		n.count, n.value = fn.Len(), nil
		return
	}
	n.count, n.children, n.kidsBuilt = 0, nil, false
	n.value = fn.Value().Raw()
}

func (n *formNode) kids() []*formNode {
	if !n.branch {
		return n.children
	}
	if n.kidsBuilt && n.kidsStamp == n.stamp {
		return n.children
	}
	old := n.children
	next := make([]*formNode, 0, n.count)
	i := 0
	for c := range n.node.Children() {
		key := c.Key()
		for i < len(old) && old[i].label < key {
			i++
		}
		var vn *formNode
		if i < len(old) && old[i].label == key {
			vn = old[i]
			i++
		} else {
			path := key
			if n.path != "" {
				path = n.path + "." + key
			}
			vn = &formNode{path: path, label: key, depth: n.depth + 1}
		}
		vn.take(c)
		next = append(next, vn)
	}
	n.children, n.kidsStamp, n.kidsBuilt = next, n.stamp, true
	return next
}

func (n *formNode) rendered(width int) string {
	if n.rowWidth != width || n.rowGuide != n.guide || n.rowPad != n.pad || n.rowOpen != n.open || n.rowPeek != n.peek || n.rowCount != n.countKey() || n.rowTitle != n.title || n.rowBadge != n.badge || n.rowSum != n.summary {
		n.row, n.tail = renderTreeRow(n, width)
		n.badgeEnd = 0
		if n.tail > 0 && n.badge > 0 {
			n.badgeEnd = min(n.tail+n.badge, len(n.row))
		}
		n.rowWidth, n.rowGuide, n.rowPad, n.rowOpen, n.rowPeek, n.rowCount, n.rowTitle, n.rowBadge, n.rowSum = width, n.guide, n.pad, n.open, n.peek, n.countKey(), n.title, n.badge, n.summary
	}
	return n.row
}

func (n *formNode) rowDims() rowSpans {
	s := rowSpans{lead: len(n.lead()), tail: n.tail}
	if n.badgeEnd > 0 {
		s.badgeAt, s.badgeEnd = n.tail, n.badgeEnd
	}
	return s
}

func (n *formNode) lead() string {
	if n.guided {
		return n.guide
	}
	return strings.Repeat("  ", max(n.depth-1, 0))
}

func (n *formNode) yankText() string { return yankFormNode(n) }

func (n *formNode) rowAside() string {
	if n.aside == nil {
		return ""
	}
	return asideText(n.aside)
}

func (n *formNode) rowText() string { return n.rendered(n.width) }

func newFormRoot(snap form.Snapshot) *formNode {
	root := &formNode{path: "", label: "form"}
	root.take(snap.RootNode())
	root.branch = true
	return root
}

func flattenGuided(n *formNode, open map[string]bool, out []*formNode, cont string, top bool) []*formNode {
	w := guideWalk{open: open, out: out}
	w.walk(n, cont, top, nil, nil)
	return w.out
}

type guideWalk struct {
	open     map[string]bool
	out      []*formNode
	shape    *viewShape
	through  map[string]bool
	unfolded map[string]bool
	mounting bool
	topology *pagerTopology
	sorts    map[string]sortSpec
}

func (w *guideWalk) walk(n *formNode, cont string, top bool, labels []string, row *viewRowKey) {
	kids := n.kids()
	if w.topology != nil && !w.topology.more && w.shape != nil && w.shape.hint.RowAria != "" {
		if n.path == "" {
			kids = onlyChild(kids, "arias")
		} else if _, head := w.shape.head(n.path); head {
			if forks := formChild(n, w.shape.hint.Through); forks != nil {
				kids = forks.kids()
				labels = append(labels[:len(labels):len(labels)], w.shape.hint.Through)
			} else {
				kids = nil
			}
		}
	}
	if w.shape != nil {
		kids = w.shape.order(labels, kids, w.open)
		if w.through[n.path] && w.shape.hint.Through != "" && w.topology == nil {
			kids = onlyChild(kids, w.shape.hint.Through)
		}
	}
	if spec, ok := w.sorts[n.path]; ok {
		kids = sortedKids(kids, spec)
	}
	pointer := w.pointer(n)
	if pointer {
		kids = w.ownKids(n, kids)
	}
	pad, rowPad := 0, 0
	for _, c := range kids {
		switch {
		case c.leaf():
			pad = max(pad, min(displayWidth(c.label), labelPadMax))
		case w.shape.asides(append(labels[:len(labels):len(labels)], c.label)):
			rowPad = max(rowPad, min(displayWidth(c.label), labelPadMax))
		}
	}
	for i, c := range kids {
		last := i == len(kids)-1 && !pointer
		c.guided, c.pad = true, pad
		if !c.leaf() {
			c.pad = rowPad
		}
		c.open = !c.leaf() && w.open[c.path]
		switch {
		case top:
			c.guide, c.cont = "", ""
		case last:
			c.guide, c.cont = cont+"└─ ", cont+"   "
		default:
			c.guide, c.cont = cont+"├─ ", cont+"│  "
		}
		if c.leaf() && c.label != "" && displayWidth(c.label) > labelPadMax {
			c.pad = 0
		}
		w.out = append(w.out, c)
		segs := append(labels[:len(labels):len(labels)], c.label)
		under := row
		c.peek, c.title, c.badge, c.aside, c.summary = "", "", 0, nil, false
		c.counted, c.countTxt = false, ""
		if w.shape != nil {
			under = w.shape.note(c, segs, row)
			if !c.open || w.through[c.path] || w.topology != nil {
				c.peek, c.badge = w.shape.peek(c)
			}
			c.aside, c.summary = w.shape.aside(c)
			c.title = w.shape.title(c)
			if _, head := w.shape.head(c.path); head && w.topology != nil && w.shape.hint.RowAria != "" {
				c.counted, c.countTxt = true, childCountText(c)
			}
		}
		if c.open {
			w.walk(c, c.cont, false, segs, under)
		}
	}
}

func (w *guideWalk) pointer(n *formNode) bool {
	mount := w.shape.mountKey()
	if !w.mounting || mount == "" || w.topology != nil && !w.topology.more && w.shape.hint.RowAria != "" {
		return false
	}
	if _, head := w.shape.head(n.path); !head {
		return false
	}
	c := formChild(n, mount)
	return c != nil && c.leaf() && leafText(n, mount) != ""
}

func (w *guideWalk) ownKids(n *formNode, kids []*formNode) []*formNode {
	mount := w.shape.mountKey()
	out := make([]*formNode, 0, len(kids))
	for _, c := range kids {
		if c.label == mount && (w.topology == nil || !w.topology.more) || c.leaf() && !w.unfolded[n.path] && (w.topology == nil || !w.topology.more) {
			continue
		}
		out = append(out, c)
	}
	return out
}

const labelPadMax = 24

func onlyChild(kids []*formNode, label string) []*formNode {
	for _, c := range kids {
		if c.label == label {
			return []*formNode{c}
		}
	}
	return nil
}

func flattenFormTree(n *formNode, open map[string]bool, out []*formNode) []*formNode {
	for _, c := range n.kids() {
		out = append(out, c)
		if !c.leaf() && open[c.path] {
			out = flattenFormTree(c, open, out)
		}
	}
	return out
}

func renderTreeRow(n *formNode, width int) (string, int) {
	line := n.lead() + n.name()
	tail := 0
	switch {
	case n.leaf():
		line += ": " + strings.Repeat(" ", max(n.pad-displayWidth(n.label), 0)) + leafPreview(n.label, n.value)
	case n.summary:
		if n.peek != "" {
			line += strings.Repeat(" ", max(n.pad-displayWidth(n.label), 0)) + "  "
			tail = len(line)
			line += n.peek
		}
	case n.open && n.peek == "":
		line += n.sizeText()
	case n.peek != "":
		line += n.sizeText() + "  "
		tail = len(line)
		line += n.peek
	default:
		if inline, ok := inlineBranch(n); ok {
			line += ": " + inline
			break
		}
		line += n.sizeText()
		if peek := branchPeek(n); peek != "" {
			line += "  "
			tail = len(line)
			line += peek
		}
	}
	line = clipToWidthEllipsis(line, width)
	if tail >= len(line) {
		tail = 0
	}
	return line, tail
}

const inlineMax = 3

func inlineBranch(n *formNode) (string, bool) {
	if !n.node.Valid() || n.size() == 0 || n.size() > inlineMax {
		return "", false
	}
	var parts []string
	for c := range n.node.Children() {
		if !c.Leaf() {
			return "", false
		}
		raw := c.Value().Raw()
		if t := bytes.TrimSpace(raw); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
			return "", false
		}
		parts = append(parts, c.Key()+": "+leafPreview(c.Key(), raw))
	}
	text := "{" + strings.Join(parts, ", ") + "}"
	if displayWidth(text) > 60 {
		return "", false
	}
	return text, true
}

const peekKeys = 4

func branchPeek(n *formNode) string {
	if !n.node.Valid() {
		return ""
	}
	var names []string
	more := false
	for c := range n.node.Children() {
		if len(names) == peekKeys {
			more = true
			break
		}
		names = append(names, c.Key())
	}
	if len(names) == 0 {
		return ""
	}
	text := strings.Join(names, " · ")
	if more {
		text += " …"
	}
	return text
}

func renderFormRow(n *formNode, width int, selected bool) string {
	indent := n.lead()
	line := indent + n.label
	if n.leaf() {
		line += ": " + leafPreview(n.label, n.value)
	} else {
		line += fmt.Sprintf(" (%d)", n.size())
	}
	// Columns, not bytes.
	line = clipToWidthEllipsis(line, width)
	if selected {
		return "\x1b[7m" + line + strings.Repeat(" ", max(0, width-displayWidth(line))) + "\x1b[0m"
	}
	return line
}

const (
	epochMSLow  = 1_000_000_000_000
	epochMSHigh = 100_000_000_000_000
)

func leafPreview(label string, raw json.RawMessage) string {
	if ms, ok := epochMS(label, raw); ok {
		return time.UnixMilli(ms).Local().Format("2006-01-02 15:04:05")
	}
	return formValuePreview(raw)
}

func epochMS(label string, raw json.RawMessage) (int64, bool) {
	if label != "at" && !strings.HasSuffix(label, "_at") {
		return 0, false
	}
	ms, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	return ms, err == nil && ms >= epochMSLow && ms < epochMSHigh
}

func formValuePreview(raw json.RawMessage) string {
	const cols = 120
	raw = withoutHTMLEscapes(raw)
	var b strings.Builder
	w, space := 0, false
	for _, r := range string(raw) {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			w++
			space = false
		}
		b.WriteRune(r)
		w += runewidth.RuneWidth(r)
		if w > cols+1 {
			break
		}
	}
	return clipToWidthEllipsis(b.String(), cols)
}

func openBranch(n *formNode, open map[string]bool) {
	open[n.path] = !open[n.path]
}

// A JSON string that itself parses as JSON is unwrapped and indented.
func formValueLines(raw json.RawMessage, width int) []string {
	var out []string
	if lines, ok := prettyJSON(raw); ok {
		out = lines
	} else {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			out = strings.Split(string(raw), "\n")
		} else if lines, ok := prettyJSON(json.RawMessage(s)); ok {
			out = lines
		} else {
			out = strings.Split(s, "\n")
		}
	}
	// Escapes are stripped at the source as well as at the paint; the yank is
	// untouched.
	wrapped := make([]string, 0, len(out))
	for _, l := range out {
		wrapped = append(wrapped, wrapPlain(pitText(strings.TrimRight(l, "\r")), max(width, 20))...)
	}
	return wrapped
}

func prettyJSON(b []byte) ([]string, bool) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') {
		return nil, false
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, t, "", "  "); err != nil {
		return nil, false
	}
	return strings.Split(buf.String(), "\n"), true
}

// wrapPlain breaks at display width, one pass; wrappedValue caches it.
func wrapPlain(s string, width int) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	start, w, lastSpace := 0, 0, -1
	for i, r := range s {
		rw := runewidth.RuneWidth(r)
		if w+rw > width && i > start {
			if lastSpace > start && lastSpace-start > width/2 {
				out = append(out, s[start:lastSpace])
				start = lastSpace + 1
			} else {
				out = append(out, s[start:i])
				start = i
			}
			lastSpace, w = -1, 0
			for _, rr := range s[start:i] {
				w += runewidth.RuneWidth(rr)
			}
		}
		if r == ' ' {
			lastSpace = i
		}
		w += rw
	}
	return append(out, s[start:])
}

// A branch yanks as the object it stands for, so a yank is always valid JSON.
func yankFormNode(n *formNode) string {
	if n.leaf() {
		return string(n.value)
	}
	var raw json.RawMessage
	if n.node.Valid() {
		enc, err := n.node.Encode()
		if err != nil {
			return ""
		}
		raw = enc
	} else {
		raw = encodeFormChildren(n)
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return ""
	}
	return buf.String()
}

func encodeFormChildren(n *formNode) json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, c := range n.children {
		if c.leaf() {
			out[c.label] = c.value
			continue
		}
		out[c.label] = encodeFormChildren(c)
	}
	b, _ := json.Marshal(out)
	return b
}

// OSC 52 works over ssh and in tmux without a helper binary; a terminal may refuse.
func copyToClipboard(w *os.File, text string) {
	fmt.Fprintf(w, "\x1b]52;c;%s\x07", base64.StdEncoding.EncodeToString([]byte(text)))
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func withoutHTMLEscapes(raw json.RawMessage) json.RawMessage {
	var s string
	if len(raw) == 0 || raw[0] != '"' || !bytes.Contains(raw, []byte(`\u00`)) || json.Unmarshal(raw, &s) != nil {
		return raw
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(s) != nil {
		return raw
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}
