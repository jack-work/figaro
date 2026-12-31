package cli

import (
	"io"
	"time"

	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	ldmouse "github.com/jack-work/figaro/internal/livelog/render/mouse"
	"github.com/jack-work/figaro/sdk/aria"
)

const (
	altScreenOn  = "\x1b[?1049h"
	altScreenOff = "\x1b[?1049l"
)

type transcript struct {
	dukeTitle string
	typedBy   string

	out    io.Writer
	view   ldrender.NodeView
	client *aria.Client
	status *sessionStatus

	active      bool
	keys        keysAwaitingPaint
	pit         pit
	helpFrom    keyMode
	helpAll     bool
	queuedByKey bool

	full              bool
	focused           pitFocus
	head              questionHead
	handoff           ruleHandoff
	floorRule         floorRuleState
	wake              func(time.Duration)
	waking            bool
	after             func(time.Duration, func())
	held              bool
	holdGen           int
	gapSince          time.Time
	gapWaking         bool
	awaiting          bool
	awaitGen          int
	awaitShown        int
	awaitInput        []awaitedInput
	switching         uint64
	switchSeq         uint64
	subjectGen        uint64
	queueDismissed    bool
	quietDrain        bool
	queuedRows        []string
	queued            []queuedItem
	queueOpen         map[uint64]bool
	queuedErr         string
	queuedFetch       func()
	command           func(string)
	completer         func(string) []string
	composerCompleter func(string) []string
	sendComposer      func(string)
	decideComposer    func(question string, choices []string)
	decision          *decision
	openForm          func()
	openStudies       func(tab int)
	dropRow           func(pit, id, next string)
	attendAria        func(id string)
	visit             func(ariaVisit)
	sendTo            func(to, handle, text string)
	openState         func(id string)
	ariaHop           func(dir int)
	attendParent      func()
	confirm           *confirmAsk
	openPath          func(path string)
	runProgram        func(spec, text string)
	w, h              int
	tick              int

	prev        []string
	prefix      string
	altPending  bool
	altOn       bool
	now         func() time.Time
	lastFull    time.Time
	trustScreen bool
	lineKey     []sliceKey
	offset      int
	wantTop     bool
	kept        bool
	follow      bool
	pending     string
	count       int
	keyCount    int
	again       *repeatedStep
	dropped     *repeatedStep
	owed        int

	comments  *commentIndex
	entryOpen map[nodeRef]bool

	batch   int
	dirty   bool
	gate    func() bool
	painted func()

	inSearch   bool
	searchDir  int
	searchFrom string
	query      string
	matchQuery string
	matchAt    searchHit

	box          boxKind
	cmdline      lineEditor
	ask          *boxQuestion
	askline      lineEditor
	draft        lineEditor
	composerMode composerKeys
	composerMark int
	composerKind visualKind
	composerHeld bool
	optline      lineEditor
	askOptions   bool
	menu         *completionMenu
	notes        *notificationStore
	noticeTTL    *time.Duration
	jumpNote     string
	jump         *transcriptJump

	search *transcriptSearch

	from aria.Anchor

	tailTuned bool
	tailWant  int
	windowRev uint64
	rowRev    uint64

	rowCache    map[sliceKey]cachedMessage
	stickyCache map[sliceKey]stickyQuestion
	openMemo    openMemo
	cacheW      int
	otherWidths []widthRows
	lazy        lazyRows
	selection   nodeSelection
	visual      visualSelection
	expanded    map[nodeRef]bool
	metaOpen    map[nodeRef]bool

	index       lineIndex
	ruleStr     string
	ruleW       int
	headRuleStr string
	headRuleW   int
	rowBuf      []string
	frameRefs   []nodeRef
	frameBody   int
	lineBuf     []string
	keepBuf     map[int]bool
	paintBuf    []byte
	predBuf     []string
	keysNew     []uint32
	keysOld     []uint32
	screenSpare []string
}

func newTranscript(out io.Writer, w, h int, view ldrender.NodeView, client *aria.Client, figaroID string, startedAt time.Time) *transcript {
	t := &transcript{
		out: out, view: view, client: client, w: w, h: h,
		rowCache: map[sliceKey]cachedMessage{}, stickyCache: map[sliceKey]stickyQuestion{},
		expanded: map[nodeRef]bool{}, metaOpen: map[nodeRef]bool{},
		notes: newNotificationStore(),
	}
	t.setStatus(newSessionStatus(figaroID, startedAt))
	return t
}

func (t *transcript) setStatus(s *sessionStatus) {
	if s == nil {
		return
	}
	s.notes = t.notes
	if t.noticeTTL != nil {
		s.setNoticeTTL(*t.noticeTTL)
	}
	t.status = s
}

func (t *transcript) setNoticeTTL(d time.Duration) {
	t.noticeTTL = &d
	if t.status != nil {
		t.status.setNoticeTTL(d)
	}
}

func (t *transcript) enter() {
	t.active, t.follow, t.prev = true, true, nil
	t.pending, t.inSearch, t.query, t.matchQuery = "", false, "", ""
	t.count = 0
	t.dropRepeat()
	t.searchDir = 1
	t.box, t.jumpNote, t.jump = boxNone, "", nil
	t.cmdline.reset()
	t.menu = nil
	t.client.SetClosedLimit(0)
	t.from = aria.Anchor{}
	t.invalidateWindow()
	t.resetToTail()
	t.prefix = altScreenOn + ldmouse.Enable
	t.altPending = true
	t.render()
}

func (t *transcript) leave() {
	t.active = false
	t.selection = nodeSelection{}
	t.prefix = ""
	t.altPending = false
	t.client.SetClosedLimit(transcriptTailLimit)
	if t.altOn {
		io.WriteString(t.out, ldmouse.Disable+altScreenOff)
		t.altOn = false
	}
	t.prev = nil
}

func (t *transcript) scroll(delta int) {
	t.wantTop = false
	t.stopFollowing()
	t.offset += delta
	if _, maxOff := t.layout(len(t.footLines())); t.offset > maxOff {
		pagerTail(t)
	}
}

func (t *transcript) scrollNotch(delta int) {
	if t.follow && delta < 0 {
		t.stopFollowing()
		return
	}
	t.scroll(delta)
}

func (t *transcript) scrollBy(delta int) {
	if !t.active {
		return
	}
	t.scrollNotch(delta)
	t.render()
}

func (t *transcript) subjectID() string {
	if t.status == nil {
		return ""
	}
	return t.status.figaroID
}

func (t *transcript) messages() []aria.Message {
	out := make([]aria.Message, 0, t.client.Count())
	t.forEachMessage(func(m aria.Message) { out = append(out, m) })
	return out
}

func (t *transcript) setSize(w, h int) {
	if w == t.w && h == t.h {
		return
	}
	t.w, t.h = w, h
	t.prev = nil
	t.rowRev++
	t.openMemo = openMemo{}
	t.swapWidthCaches()
}

func (t *transcript) resize(w, h int) {
	if t.visual.active() {
		t.completeRows()
	}
	anchor, within := t.viewportAnchor()
	_, endOffset := t.layout(len(t.footLines()))
	pinnedToEnd := !t.follow && t.offset >= endOffset
	cursorOnScreen := t.visualCursorOnScreen()
	var pinCur, pinAnchor visualPin
	if t.visual.active() {
		t.buildIndex()
		pinCur = t.visualPin(t.visual.cursor)
		if t.visual.highlighted() {
			pinAnchor = t.visualPin(t.visual.anchor)
		}
	}
	widthChanged := w != t.w
	t.w, t.h = w, h
	t.rowRev++
	t.openMemo = openMemo{}
	t.lazy.on = widthChanged || t.lazy.on
	t.prev = nil
	t.buildIndex()
	if t.visual.active() {
		t.visual.cursor = t.visualUnpin(pinCur)
		if t.visual.highlighted() {
			t.visual.anchor = t.visualUnpin(pinAnchor)
		}
		t.visualClampCol()
	}
	t.restoreViewportAnchor(anchor, within)
	if pinnedToEnd {
		_, t.offset = t.layout(len(t.footLines()))
	}
	if cursorOnScreen {
		if line, ok := t.visualCursorLine(); ok {
			t.visualEnsureVisible(line)
		}
	}
	if t.showing(pitQueue) {
		t.refreshQueuePit()
	}
	t.render()
}

func (t *transcript) viewportAnchor() (sliceKey, int) {
	k := t.index.entryAt(t.offset)
	if t.follow || k < 0 {
		return 0, 0
	}
	e := &t.index.entries[k]
	return e.key, t.offset - entryRowsStart(e)
}

func (t *transcript) restoreViewportAnchor(key sliceKey, within int) {
	if key == 0 {
		return
	}
	for k := range t.index.entries {
		if e := &t.index.entries[k]; e.key == key {
			t.offset = max(entryRowsStart(e)+within, 0)
			return
		}
	}
}

func (t *transcript) openMessage() *aria.Message { return t.client.Open() }

func (t *transcript) stopFollowing() {
	if !t.follow {
		return
	}
	t.settle()
	t.follow = false
	_, t.offset = t.layout(len(t.footLines()))
}

func (t *transcript) retarget(client *aria.Client, figaroID string, status *sessionStatus, base int) {
	t.client = client
	t.setStatus(status)
	t.switching = 0
	t.subjectGen++
	keepScroll := t.keepsScroll(base)
	t.kept = keepScroll
	t.rowCache = keepRowsBelow(t.rowCache, base)
	t.stickyCache = keepStickyBelow(t.stickyCache, base)
	t.expanded = keepRefsBelow(t.expanded, base)
	t.metaOpen = keepRefsBelow(t.metaOpen, base)
	if !keepScroll {
		t.from = aria.Anchor{}
		t.offset = 0
		t.follow = true
	}
	t.tailTuned, t.tailWant = false, 0
	t.openMemo = openMemo{}
	if !t.selection.below(base) {
		t.selection = nodeSelection{}
	}
	if !t.visual.below(base) {
		t.visual = visualSelection{}
	}
	t.index = lineIndex{}
	t.resetLazy()
	t.dropWidthStash()
	t.lineKey = t.lineKey[:0]
	t.frameRefs = t.frameRefs[:0]
	t.invalidateWindow()

	t.jump, t.jumpNote = nil, ""
	t.search = nil
	t.inSearch, t.query, t.matchQuery = false, "", ""
	t.searchDir = 1
	t.pending, t.count = "", 0
	t.dropRepeat()

	t.prev = nil
	if t.active {
		t.client.SetClosedLimit(0)
	}
}

func (t *transcript) keepsScroll(base int) bool {
	if base <= 0 || t.follow {
		return false
	}
	i := t.index.entryAt(t.offset)
	if i < 0 {
		return false
	}
	e := &t.index.entries[i]
	return !e.isGap() && e.turn > 0 && e.turn < base
}

func keepRowsBelow(src map[sliceKey]cachedMessage, base int) map[sliceKey]cachedMessage {
	out := make(map[sliceKey]cachedMessage, len(src))
	for k, v := range src {
		if k.turn() < base {
			out[k] = v
		}
	}
	return out
}

func keepStickyBelow(src map[sliceKey]stickyQuestion, base int) map[sliceKey]stickyQuestion {
	out := make(map[sliceKey]stickyQuestion, len(src))
	for k, v := range src {
		if k.turn() < base {
			out[k] = v
		}
	}
	return out
}

func keepRefsBelow(src map[nodeRef]bool, base int) map[nodeRef]bool {
	out := make(map[nodeRef]bool, len(src))
	for r, v := range src {
		if r.turn < base {
			out[r] = v
		}
	}
	return out
}
