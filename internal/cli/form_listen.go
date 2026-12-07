package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/sdk"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/form/replica"
	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
)

func openFormView(acli *sdk.Angelus, ariaID string, loaded *config.Loaded, onChange func()) (*formView, func(), error) {
	ctx, cancel := context.WithCancel(context.Background())

	spec, intrinsic := splitIntrinsic(ariaID)
	if !knownIntrinsic(intrinsic) {
		cancel()
		return nil, nil, fmt.Errorf("no intrinsic %q (have: %s; %s is the host's own form, and is implied)",
			intrinsic, strings.Join(intrinsicNames(), ", "), intrinsicState)
	}

	resolvedID, ep, err := resolveTargetEndpoint(ctx, loaded, acli, spec, false, dressing{})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	view, closeView, _, err := openFormViewOn(ctx, cancel, ep, resolvedID, intrinsic, onChange, func() {})
	return view, closeView, err
}

func openFormViewOn(ctx context.Context, cancel context.CancelFunc, ep sdk.Addr, resolvedID, intrinsic string, onChange func(), release func()) (*formView, func(), <-chan struct{}, error) {
	mirror := &formMirror{}
	view := &formView{mirror: mirror, out: os.Stdout, open: map[string]bool{},
		aria: resolvedID, intrinsic: intrinsic}
	view.openOverlay = func(id string, changed func()) (*formView, func(), <-chan struct{}, error) {
		octx, ocancel := context.WithCancel(ctx)
		return openFormViewOn(octx, ocancel, sdk.Addr{Endpoint: ep.Endpoint, ID: id}, id, "", changed, func() {})
	}
	kick := newFormKicker(onChange)
	var rep atomic.Pointer[replica.Replica]

	// Subscribe before seeding: a seed older than a delta in hand is caught by
	// the version check; the other order drops deltas.
	var again atomic.Pointer[func()]
	f, err := followAcrossRestarts(ctx, ep,
		func(method string, params json.RawMessage) {
			if method != rpc.MethodFormDelta {
				return
			}
			var d rpc.FormDelta
			if json.Unmarshal(params, &d) != nil {
				return
			}
			// Every form of the host rides the same notification.
			if d.Intrinsic != intrinsic {
				return
			}
			if r := rep.Load(); r != nil {
				r.Delta(d)
				return
			}
			switch mirror.apply(d) {
			case formResync:
				view.resync()
			case formIncompatible:
				view.stop(fmt.Sprintf("this daemon speaks form schema %d, this client speaks %d: not tracking",
					d.Schema, rpc.FormDeltaSchema))
			}
			kick.kick()
		}, func(*sdk.Aria) {
			if fn := again.Load(); fn != nil {
				(*fn)()
			}
		})
	if err != nil {
		cancel()
		release()
		kick.close()
		return nil, nil, nil, fmt.Errorf("dial aria: %w", err)
	}
	if !formPitEditable(intrinsic) {
		view.refetch = func() (*rpc.FormResponse, error) {
			rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rcancel()
			return f.aria().FormOf(rctx, intrinsic)
		}
		resync := view.resync
		again.Store(&resync)
		view.resync()
		return view, func() { view.closeOverlay(); f.Close(); release(); cancel(); kick.close() }, f.Done(), nil
	}

	failed := make(chan struct{})
	var failOnce sync.Once
	var transport replica.Transport = ariaTransport{aria: f.aria, loaded: view.present}
	var resuming *resumingTransport
	if cache := formCacheOf(ep); cache != nil {
		resuming = newResumingTransport(cache, func(ctx context.Context, client string, since, incarnation uint64) (*rpc.FormResponse, error) {
			return f.aria().FormResume(ctx, client, since, incarnation)
		}, func(ctx context.Context, req rpc.SetRequest) (*rpc.SetResponse, error) {
			return f.aria().SetWith(ctx, req)
		}, view.present)
		transport = resuming
	}
	primed := resuming != nil && resuming.Primed()
	r := replica.New(newReplicaClient(), transport, replica.Options{
		Debounce: formEditDebounce,
		MaxWait:  formEditMaxWait,
		OnChange: func(_, _ form.Snapshot) { kick.kick() },
		OnIncompatible: func(schema int) {
			go view.stop(fmt.Sprintf("this daemon speaks form schema %d, this client speaks %d: not tracking",
				schema, rpc.FormDeltaSchema))
		},
		OnRefused: func(_ uint64, err error) {
			view.refuse(err)
			kick.kick()
		},
		Final: undecodable,
		OnFailed: func(err error) {
			view.stop(err.Error())
			failOnce.Do(func() { close(failed) })
		},
	})
	rep.Store(r)
	if primed {
		r.Reload()
	}
	lost := r.Lost
	again.Store(&lost)
	view.src = replicaSource{r}
	go stopPitWhenLinkDies(f.Done(), ctx.Done(), view, r)
	notePit(resolvedID, r.Pending)
	select {
	case <-r.Ready():
	case <-failed:
	case <-time.After(5 * time.Second):
		view.noticeUnlessStopped("the form has not loaded yet")
	}
	return view, func() {
		view.closeOverlay()
		if r.Pending() > 0 {
			fctx, fcancel := context.WithTimeout(context.Background(), formFlushOnClose)
			_ = r.Flush(fctx)
			fcancel()
		}
		if resuming != nil {
			resuming.Keep(r.Confirmed())
		}
		r.Close()
		f.Close()
		release()
		cancel()
		kick.close()
	}, f.Done(), nil
}

var pitLedger struct {
	sync.Mutex
	pits []pitEntry
}

type pitEntry struct {
	form    string
	pending func() int
}

func notePit(form string, pending func() int) {
	pitLedger.Lock()
	defer pitLedger.Unlock()
	pitLedger.pits = append(pitLedger.pits, pitEntry{form: form, pending: pending})
}

func reportUnansweredPitEdits(w io.Writer) {
	pitLedger.Lock()
	pits := pitLedger.pits
	pitLedger.pits = nil
	pitLedger.Unlock()
	for _, p := range pits {
		if n := p.pending(); n > 0 {
			fmt.Fprintf(w, "%d form edit(s) to %s were not confirmed\n", n, p.form)
		}
	}
}

func stopPitWhenLinkDies(link, closing <-chan struct{}, view *formView, r *replica.Replica) {
	select {
	case <-link:
	case <-closing:
		return
	}
	unanswered := r.Pending()
	r.Close()
	note := "this form's connection closed: reopen the form to edit again"
	if unanswered > 0 {
		note = fmt.Sprintf("this form's connection closed with %d edit(s) unanswered: reopen the form to see what landed", unanswered)
	}
	view.stop(note)
}

func formPitEditable(intrinsic string) bool {
	return intrinsic == "" && !daemonLacks(rpc.CapFormSeq)
}

func runFormListen(loaded *config.Loaded, ariaID string) {
	runListenIntrinsic(loaded, ariaID, "", "", true, "", resolveTargetEndpoint)
}

// formView: a delta arrives on the notifier's goroutine while a key is handled, so
// every entry takes mu.
type formView struct {
	mu        sync.Mutex
	mirror    *formMirror
	src       formSource
	out       *os.File
	aria      string
	intrinsic string // "" is the host's own form
	open      map[string]bool
	openRev   uint64
	wrapped   map[string]wrappedLines // an opened value, wrapped once
	wraps     int
	root      *formNode
	rows      []*formNode
	items     []pitRow
	itemsKey  formItemsKey
	rev       uint64
	cursor    int
	top       int
	notice    string
	refused   bool
	touched   map[string]bool // paths under an edit the server has not answered
	stopped   bool
	access    *rpc.FormAccess
	view      *rpc.FormView
	refetch   func() (*rpc.FormResponse, error)
	closeConn func()
	repaint   func() // the host's; the view never paints itself
	change    func() // the host's: fill its : line from the selected row
	act       func(rpc.ViewAction)
	subject   func() form.Snapshot
	rowKeys   map[string]viewRowKey
	through   map[string]bool
	unfolded  map[string]bool
	mounts    map[string]*viewMount
	opener    mountOpener
	node      string
	seeks     bool
	seeking   string
	focus     func(id string)
	seeded    map[string]bool
	armed     string
	search    *formSearch
	clear     func() bool
	strip     func() string

	topology   *pagerTopology
	projection *topologyProjection
	kinded     *kindProjection

	openOverlay    overlayOpener
	overlay        *formView
	overlayClose   func()
	overlayOn      bool
	overlayDialled chan struct{}
	closing        bool
	merge          *overlayMerge
	sorts          map[string]sortSpec
}

type formSource interface {
	Shown() form.Snapshot
	Version() uint64
}

type formEditor interface {
	Edit(form.Patch) error
}

type formItemsKey struct {
	root      form.Stamp
	subject   form.Stamp
	confirmed form.Stamp
	openRev   uint64
	width     int
	notice    string
	pending   int
	search    uint64
}

type pendingReader interface {
	Read() (confirmed, shown form.Snapshot, pending int)
}

func (v *formView) source() formSource {
	if v.src != nil {
		return v.src
	}
	if v.mirror != nil {
		return v.mirror
	}
	return &formMirror{}
}

func (v *formView) changed() {
	if v.repaint != nil {
		v.repaint()
	}
}

func (v *formView) stop(reason string) {
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	v.stopped, v.notice = true, reason
	v.mu.Unlock()
	v.changed()
}

func (v *formView) resync() {
	v.mu.Lock()
	stopped := v.stopped
	v.mu.Unlock()
	if v.refetch == nil || stopped {
		return
	}
	resp, err := v.refetch()
	if undecodable(err) {
		v.stop(err.Error())
		return
	}
	if err != nil {
		v.setNotice("resync failed: " + err.Error())
		return
	}
	v.mirror.reset(resp.Snapshot, resp.Incarnation, resp.Version)
	v.present(resp)
	v.changed()
}

func noticeRows(notice string, width int) []pitRow {
	if notice == "" {
		return nil
	}
	var out []pitRow
	for _, line := range strings.Split(notice, "\n") {
		out = append(out, staticRow(clipLine(line, width)))
	}
	return out
}

func undecodable(err error) bool {
	var d *sdk.DecodeError
	return errors.As(err, &d)
}

func (v *formView) noticeUnlessStopped(text string) {
	v.mu.Lock()
	if !v.stopped {
		v.notice = text
	}
	v.mu.Unlock()
}

func (v *formView) setNotice(text string) {
	v.mu.Lock()
	v.notice = text
	v.mu.Unlock()
}

func (v *formView) Items(width int) []pitRow {
	if width <= 0 {
		width = 80
	}
	src := v.source()
	var confirmed, snap form.Snapshot
	pending := 0
	if pr, ok := src.(pendingReader); ok {
		confirmed, snap, pending = pr.Read()
	} else {
		snap = src.Shown()
	}
	snap, merge := v.overlaid(snap)
	snap = v.topologySnapshot(snap)
	if merge != nil && pending > 0 {
		confirmed = mergeOverlay(merge.view, confirmed, merge.from).snap
	}
	var subjectStamp form.Stamp
	if v.subject != nil {
		subjectStamp = v.subject().RootNode().Stamp()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	root := snap.RootNode()
	key := formItemsKey{root: root.Stamp(), subject: subjectStamp, confirmed: confirmed.RootNode().Stamp(), openRev: v.openRev, width: width, notice: v.notice, pending: pending}
	if v.search != nil {
		key.search = v.search.rev
	}
	if v.items != nil && key == v.itemsKey && v.mountsUnchangedLocked() {
		return v.items
	}
	v.touched = nil
	if pending > 0 {
		v.touched = touchedPaths(snap.Diff(confirmed))
	}
	if v.root == nil {
		v.root = newFormRoot(snap)
	} else {
		v.root.take(root)
		v.root.branch = true
	}
	if v.searching() {
		v.items = v.searchItems(snap, width)
		key.search = v.search.rev
		v.itemsKey = key
		v.rev++
		return v.items
	}
	var shape *viewShape
	if v.view != nil {
		if v.seeded == nil {
			v.seeded = map[string]bool{}
		}
		shape = &viewShape{hint: v.view, seeded: v.seeded, keys: map[string]viewRowKey{}, heads: map[string]viewRowKey{}, root: v.root}
		if v.subject != nil {
			shape.subject = v.subject()
		}
	}
	w := guideWalk{open: v.open, out: v.rows[:0], shape: shape, through: v.through, unfolded: v.unfolded, mounting: v.opener != nil, topology: v.topology, sorts: v.sorts}
	w.walk(v.root, "", true, nil, nil)
	v.rows = w.out
	v.rowKeys = nil
	hint := ""
	if shape != nil {
		v.rowKeys = shape.keys
		hint = shape.actionHint()
	}

	out := make([]pitRow, 0, len(v.rows)+1)
	out = append(out, noticeRows(v.notice, width)...)
	var held []heldMount
	pointers := map[string]bool{}
	for _, n := range v.rows {
		for len(held) > 0 && !strings.HasPrefix(n.path, held[len(held)-1].under+".") {
			out = append(out, held[len(held)-1].rows...)
			held = held[:len(held)-1]
		}
		n.width = width
		row := pitRow{textFrom: n, yankFrom: n, id: n.path}
		if v.touched[n.path] {
			row.note = "pending"
		} else if n.leaf() && v.keyDeniedLocked(n.path) {
			row.note = "read-only"
		}
		if k, ok := shape.head(n.path); ok {
			if shape.marked(n, k) {
				row.note = glyph.StateHere
			}
			row.note = merge.note(n.path, row.note)
			row.hint = hint
			if k.aria != "" {
				row.yank, row.yankFrom, row.aria = k.name, nil, k.aria
			}
		}
		if _, head := shape.head(n.path); !head && n.leaf() {
			row.note = merge.note(n.path, row.note)
			if h := merge.hint(n.path); h != "" {
				row.hint = h
			}
		}
		fid, studiedLeaf := studiedFormEntry(n.path)
		if studiedLeaf && n.leaf() {
			row.to = fid
		}
		out = append(out, row)
		if studiedLeaf && n.leaf() && v.opener != nil && v.open[n.path] {
			out = append(out, v.mountRowsLocked(n.path, fid, n.cont+"   ", width)...)
			pointers[n.path] = true
			continue
		}
		if _, head := shape.head(n.path); head && shape.mountKey() != "" {
			pointers[n.path] = true
		}
		if mount := shape.mountKey(); mount != "" && v.open[n.path] && !v.through[n.path] && (v.topology == nil || v.topology.more || shape.hint.RowAria == "") {
			if _, head := shape.head(n.path); head {
				held = append(held, heldMount{under: n.path, rows: v.mountRowsLocked(n.path, leafText(n, mount), n.cont, width)})
			}
		}
		if !n.leaf() || !v.open[n.path] {
			continue
		}
		indent := n.cont + "   "
		if entries, ok := listEntries(n.value); ok {
			for i, entry := range entries {
				id := fmt.Sprintf("%s\x00%d", n.path, i)
				row := pitRow{text: indent + entry, yank: entry, id: id}
				out = append(out, row)
			}
			continue
		}
		for i, line := range v.wrappedValue(n, width-displayWidth(indent)-2) {
			out = append(out, pitRow{
				text:     indent + line,
				yankFrom: n,
				id:       fmt.Sprintf("%s\x00%d", n.path, i),
			})
		}
	}
	for i := len(held) - 1; i >= 0; i-- {
		out = append(out, held[i].rows...)
	}
	v.dropMountsLocked(pointers)
	v.items, v.itemsKey = out, key
	v.rev++
	return out
}

type heldMount struct {
	under string
	rows  []pitRow
}

func (v *formView) keyDeniedLocked(path string) bool {
	if v.access == nil || !v.access.Writable() {
		return false
	}
	_, denied := v.access.Refusal(path)
	return denied
}

func touchedPaths(p form.Patch) map[string]bool {
	out := map[string]bool{}
	for _, ent := range p.Entries() {
		for path := ent.Key; path != "" && !out[path]; {
			out[path] = true
			i := strings.LastIndexByte(path, '.')
			if i < 0 {
				break
			}
			path = path[:i]
		}
	}
	return out
}

func (v *formView) Revision() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.rev
}

// Items runs on every paint under the render lock: wrap once per value and width,
// and bound it.
const formValueRowsMax = 500

type wrappedLines struct {
	raw []byte // compared, never copied

	width int
	lines []string
}

func (v *formView) wrappedValue(n *formNode, width int) []string {
	if c, ok := v.wrapped[n.path]; ok && c.width == width && sameBytes(c.raw, n.value) {
		return c.lines
	}
	v.wraps++
	lines := formValueLines(n.value, width)
	if len(lines) > formValueRowsMax {
		lines = append(lines[:formValueRowsMax:formValueRowsMax],
			AndMore(len(lines)-formValueRowsMax, "lines · y yanks all of it"))
	}
	if v.wrapped == nil {
		v.wrapped = map[string]wrappedLines{}
	}
	v.wrapped[n.path] = wrappedLines{raw: n.value, width: width, lines: lines}
	return lines
}

func sameBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}
	return bytes.Equal(a, b)
}

// Value rows carry "<path>\x00<n>" so every row has an id of its own.
func valuePath(id string) string {
	if i := strings.IndexByte(id, 0); i >= 0 {
		return id[:i]
	}
	return id
}

// Activate runs under the render lock: it must not repaint.
func (v *formView) Activate(id string) {
	if m, inner := v.split(id); m != nil {
		m.view.Activate(inner)
		return
	}
	path := valuePath(id)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, n := range v.rows {
		if n.path == path {
			openBranch(n, v.open)
			if !v.open[path] {
				delete(v.through, path)
				delete(v.unfolded, path)
			}
			v.openRev++
			return
		}
	}
}

func (v *formView) Expand(id string) {
	if m, inner := v.split(id); m != nil {
		m.view.Expand(inner)
		return
	}
	if v.expandStudied(id) {
		return
	}
	path := valuePath(id)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, n := range v.rows {
		if n.path != path {
			continue
		}
		switch {
		case !v.open[path] || v.through[path]:
			v.open[path] = true
			delete(v.through, path)
		case v.mounts[path] != nil && !v.unfolded[path]:
			if v.unfolded == nil {
				v.unfolded = map[string]bool{}
			}
			v.unfolded[path] = true
		default:
			return
		}
		v.openRev++
		return
	}
}

func (v *formView) Collapse(id string) string {
	if m, inner := v.split(id); m != nil {
		pointer := id[:strings.Index(id, mountSep)]
		wasOpen := m.view.isOpen(inner)
		to := m.view.Collapse(inner)
		if to == inner && !wasOpen && !strings.Contains(valuePath(inner), ".") {
			return pointer
		}
		return pointer + mountSep + to
	}
	if v.collapseStudied(id) {
		return id
	}
	path := valuePath(id)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, n := range v.rows {
		if n.path != path {
			continue
		}
		if v.open[path] && path == id {
			v.open[path] = false
			delete(v.through, path)
			delete(v.unfolded, path)
			v.openRev++
			return path
		}
		if path != id {
			return path
		}
		if len(path) > len(n.label) {
			parent := path[:len(path)-len(n.label)-1]
			if v.topology != nil && !v.topology.more && strings.HasSuffix(parent, ".forks") {
				parent = strings.TrimSuffix(parent, ".forks")
			}
			return parent
		}
		return path
	}
	return id
}

func (v *formView) ExpandAll(id string) {
	if m, inner := v.split(id); m != nil {
		m.view.ExpandAll(inner)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.root == nil {
		return
	}
	if v.open == nil {
		v.open = map[string]bool{}
	}
	var walk func(n *formNode)
	walk = func(n *formNode) {
		for _, c := range n.kids() {
			if c.leaf() {
				continue
			}
			if _, head := v.rowKeys[c.path]; head && v.opener != nil {
				continue
			}
			v.open[c.path] = true
			delete(v.through, c.path)
			walk(c)
		}
	}
	walk(v.root)
	v.openRev++
}

func (v *formView) CollapseAll(id string) string {
	if m, inner := v.split(id); m != nil {
		pointer := id[:strings.Index(id, mountSep)]
		m.view.CollapseAll(inner)
		return pointer
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	clear(v.open)
	clear(v.through)
	clear(v.unfolded)
	v.openRev++
	path := valuePath(id)
	if i := strings.IndexByte(path, '.'); i >= 0 {
		path = path[:i]
	}
	return path
}

func (v *formView) Title() string {
	title := ""
	if v.strip != nil {
		title = v.strip()
	}
	status := v.sortStatus()
	switch {
	case title == "":
		return status
	case status == "":
		return title
	}
	return title + "  " + status
}

func (v *formView) Close() {
	v.closeMounts()
	if v.closeConn != nil {
		v.closeConn()
	}
}

func clipLine(s string, width int) string {
	if len(s) <= width {
		return s
	}
	return s[:max(0, width-1)] + "…"
}

func clampInt(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (v *formView) isOpen(id string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.open[valuePath(id)]
}

func listEntries(raw json.RawMessage) ([]string, bool) {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return nil, false
	}
	out := make([]string, len(items))
	for i, it := range items {
		var s string
		switch t := bytes.TrimSpace(it); {
		case len(t) == 0 || t[0] == '{' || t[0] == '[':
			return nil, false
		case json.Unmarshal(t, &s) == nil:
			out[i] = pitText(s)
		default:
			out[i] = string(t)
		}
	}
	return out, true
}

func studiedFormEntry(path string) (string, bool) {
	fid, ok := strings.CutPrefix(path, form.StudiesKey+".")
	return fid, ok && fid != "" && !strings.Contains(fid, ".")
}

func (v *formView) studiedEntry(id string) bool {
	_, ok := studiedFormEntry(id)
	return ok && v.opener != nil && !strings.Contains(id, mountSep)
}

func (v *formView) expandStudied(id string) bool {
	if !v.studiedEntry(id) {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.open[id] = true
	v.openRev++
	return true
}

func (v *formView) collapseStudied(id string) bool {
	if !v.studiedEntry(id) {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.open[id] {
		return false
	}
	delete(v.open, id)
	v.openRev++
	return true
}
