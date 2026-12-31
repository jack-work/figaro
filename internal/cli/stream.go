package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/mark"

	"github.com/jack-work/figaro/sdk"

	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/config"
	ldmouse "github.com/jack-work/figaro/internal/livelog/render/mouse"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/tape"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk/aria"
)

const spinnerFPS = 11

const recentCursor = 1 << 60

const (
	recentContextMessages = 4
	recentContextTimeout  = 300 * time.Millisecond
)

const (
	autowrapOff = "\x1b[?7l"
	autowrapOn  = "\x1b[?7h"
	cursorHide  = "\x1b[?25l"
	cursorShow  = "\x1b[?25h"
)

func mustPromptFigaro(ctx context.Context, ep sdk.Addr, figaroID, prompt string, loaded *config.Loaded, set renderSettings, d dressing) {
	ctx, span := figOtel.Start(ctx, "cli.prompt")
	defer span.End()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	noteKeptRoute(ctx, figaroID, d.names)

	var rec *tape.Writer
	if set.record != "" {
		var terr error
		rec, terr = tape.Create(set.record, tape.Header{
			Aria:    figaroID,
			Cols:    term.Width(),
			Rows:    term.Height(),
			Term:    os.Getenv("TERM"),
			Binary:  boot.BuildRevision(),
			Command: strings.Join(os.Args, " "),
		})
		if terr != nil {
			die("record: %s", terr)
		}
		defer func() {
			if cerr := rec.Close(); cerr != nil {
				slog.Error("tape close", "err", cerr)
			}
		}()
	}

	runSession(ctx, cancel, sessionOpts{
		figaroID: figaroID, ep: ep, loaded: loaded, set: set,
		prompt: prompt, dress: d, tape: rec, ownsSubject: true,
	})
}

func interruptExit(wasRunning bool) int {
	if wasRunning {
		return exitInterrupted
	}
	return 0
}

type interactiveInput struct {
	tc     term.Client
	readAt time.Time
	lt     *livelogTurn
	fcli   transcriptReadClient

	studies studiesPit

	subject        *sdk.Aria
	acli           *sdk.Angelus
	loaded         *config.Loaded
	tap            transport.Tap
	seed           seedPlan
	parked         map[string]*parkedSubject
	parkOrder      []string
	lineageEpoch   uint64
	ownsSubject    bool
	subjectGen     uint64
	subjectDead    chan struct{}
	visits         *visits
	replaying      bool
	tape           sdk.Addr
	recordedWindow int
	held           heldSends
	hopMu          sync.Mutex
	queueEpoch     string
	queueDebut     map[uint64]time.Time
	debutTimer     func() bool
	intrinsics     *intrinsicMirrors
	bound          *formMirror
	catalog        *formMirror
	draftQua       func(ctx context.Context, text string) (*rpc.QuaResponse, error)
	login          *loginSession
	interrupting   bool
	hangup         hangupClient
	prompt         string
	dress          dressing
	sendCursor     int
	doneCh         chan struct{}
	turnFailed     bool
	ownTurn        chan struct{}
	noTurn         chan struct{}
	ownOnce        sync.Once
	noOnce         sync.Once
	watchInquiry   bool
	startInline    bool
	mu             *renderLock
	set            *renderSettings
	figaroID       string
	cancel         context.CancelFunc
	life           context.Context
	disconnectCh   chan struct{}
	copyCancel     context.CancelFunc
	copyGen        uint64
	copyPlan       selectionCopyPlan
	copyFailed     bool
	copyFailedLo   selectionPoint
	copyFailedHi   selectionPoint
	searchCancel   context.CancelFunc
	searchGen      uint64
	searchQuery    string
	searchDone     chan struct{}
	pageInFlight   bool
	pageDone       chan struct{}
	pageGen        uint64
	pageCancel     context.CancelFunc
	pageWanted     bool
	caughtUp       bool
	gate           inputGate
	suspendTerm    func()
	resumeTerm     func()
	lastNL         byte
}

type hangupClient interface {
	Hangup(context.Context, rpc.QueueDisposition) (*rpc.InterruptResponse, error)
}

type transcriptReadClient interface {
	Read(context.Context, aria.Anchor, int) (aria.Page, error)
	ReadBefore(context.Context, aria.Anchor, int) (aria.Page, error)
	Queued(context.Context) (*rpc.QueuedResponse, error)
}

type tailReader interface {
	ReadBeforeFloor(ctx context.Context, at, floor aria.Anchor, budget int) (aria.Page, error)
}

func (in *interactiveInput) enterTranscript() { in.enterPager(true) }

func (in *interactiveInput) enterFormPager() { in.enterPager(false) }

func (in *interactiveInput) enterPager(history bool) {
	in.mu.Lock()
	already := in.lt.transcriptActive()
	seeded := in.lt.hasSeed()
	if !history {
		in.caughtUp = true
	}
	in.mu.Unlock()
	if already {
		return
	}
	if !history {
		in.mu.Lock()
		in.lt.enterTranscript()
		in.lt.setQueuedFetch(in.refreshQueued)
		in.mu.Unlock()
		return
	}
	if seeded {
		in.mu.Lock()
		in.caughtUp = true
		in.lt.enterTranscript()
		in.lt.setQueuedFetch(in.refreshQueued)
		in.lt.setHistoryFetcher(in.historyFetcher())
		in.mu.Unlock()
		in.chaseHistory()
		return
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	read := mark.Span("hop.read", "kind", "enter")
	r, rerr := in.fcli.ReadBefore(rctx, aria.Anchor{Turn: recentCursor}, wireBudget(transcriptPageSize))
	read("parts", len(r.Parts), "err", rerr != nil)
	rcancel()
	in.mu.Lock()
	in.caughtUp = rerr == nil
	in.lt.enterTranscript()
	in.lt.setQueuedFetch(in.refreshQueued)
	in.lt.setHistoryFetcher(in.historyFetcher())
	if rerr == nil {
		in.lt.apply(r)
		in.lt.setMoreBefore(r.More.Before)
	}
	in.mu.Unlock()
	in.chaseHistory()
}

func (in *interactiveInput) chaseHistory() {
	in.mu.Lock()
	in.lt.tr.settle()
	want := in.chaseWantedLocked()
	in.mu.Unlock()
	if want {
		in.pageTranscript()
	}
}

func (in *interactiveInput) pagerCatchUp() {
	if in.caughtUp {
		return
	}
	in.caughtUp = true
	goSettled(func() { in.readHistoryIntoPager() })
}

func (in *interactiveInput) reseedIfEmpty() {
	in.mu.Lock()
	owed := in.lt.transcriptActive() && !in.caughtUp && in.fcli != nil
	if owed {
		in.caughtUp = true
	}
	in.mu.Unlock()
	if owed {
		goSettled(func() { in.readHistoryIntoPager() })
	}
}

func (in *interactiveInput) readHistoryIntoPager() {
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	read := mark.Span("hop.read", "kind", "catchup")
	r, rerr := in.fcli.ReadBefore(rctx, aria.Anchor{Turn: recentCursor}, wireBudget(transcriptPageSize))
	read("parts", len(r.Parts), "err", rerr != nil)
	rcancel()
	in.mu.Lock()
	defer in.mu.Unlock()
	if rerr != nil {
		in.caughtUp = false
		return
	}
	in.lt.apply(r)
	in.lt.setMoreBefore(r.More.Before)
	in.lt.invalidateTranscriptWindow()
	in.lt.render()
	if in.chaseWantedLocked() {
		goSettled(func() { in.pageTranscript() })
	}
}

func (in *interactiveInput) chaseWantedLocked() bool {
	return in.lt.transcriptWantsHistory()
}

func (in *interactiveInput) pageTranscript() {
	in.mu.Lock()
	if query, searching := in.lt.transcriptHistorySearch(); searching {
		if in.searchCancel == nil {
			ctx, cancel := context.WithCancel(context.Background())
			in.searchGen++
			gen := in.searchGen
			done := make(chan struct{})
			in.searchCancel = cancel
			in.searchQuery = query
			in.searchDone = done
			go in.pageTranscriptSearch(ctx, cancel, done, gen, query)
		}
		in.mu.Unlock()
		return
	}
	if in.pageInFlight {
		if in.pageGen == in.lt.tr.subjectGen {
			in.mu.Unlock()
			return
		}
		in.pageCancel()
		in.pageInFlight, in.pageDone = false, nil
	}
	req, need := in.lt.transcriptPageCursor()
	if !need {
		in.mu.Unlock()
		return
	}
	in.pageInFlight = true
	done := make(chan struct{})
	in.pageDone = done
	in.pageGen = in.lt.tr.subjectGen
	ctx, cancel := context.WithCancel(context.Background())
	in.pageCancel = cancel
	in.mu.Unlock()
	goSettled(func() {
		defer cancel()
		in.prefetchTranscriptPages(ctx, req, done)
	})
}

func (in *interactiveInput) prefetchTranscriptPages(ctx context.Context, req transcriptPageRequest, done chan struct{}) {
	defer close(done)
	for {
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		var err error
		if req.fill != nil {
			err = in.lt.fillGap(rctx, *req.fill)
		}
		var messages aria.Page
		if req.fill == nil {
			messages, err = in.readTranscriptPage(rctx, req)
		}
		rcancel()

		in.mu.Lock()
		if in.pageDone != done {
			in.mu.Unlock()
			return
		}
		stale := in.lt.tr.pageIsStale(req)
		if err != nil && !stale {
			in.lt.transcriptPageFailed()
			in.pageInFlight, in.pageDone = false, nil
			in.mu.Unlock()
			return
		}
		switch {
		case stale:
		case req.fill != nil:
			in.lt.transcriptFilled()
		default:
			in.lt.transcriptApplyPage(req, messages)
		}
		if !stale && req.seek != 0 && in.lt.tr.jump == nil {
			in.pageInFlight, in.pageDone = false, nil
			in.mu.Unlock()
			return
		}
		next, need := in.lt.transcriptPageCursor()
		if !need || in.lt.transcriptSearchingHistory() {
			in.pageInFlight, in.pageDone = false, nil
			in.mu.Unlock()
			return
		}
		req = next
		in.mu.Unlock()
	}
}

func (in *interactiveInput) pageTranscriptSearch(ctx context.Context, cancel context.CancelFunc, done chan struct{}, gen uint64, query string) {
	defer close(done)
	defer cancel()
	for {
		in.mu.Lock()
		if !in.searchMatchesLocked(gen, query) {
			in.mu.Unlock()
			return
		}
		req, need := in.lt.transcriptPageCursor()
		if !need {
			in.finishSearchWorkerLocked(gen)
			in.mu.Unlock()
			return
		}
		in.mu.Unlock()

		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		var (
			messages aria.Page
			err      error
		)
		if req.fill != nil {
			err = in.lt.fillGap(rctx, *req.fill)
		} else {
			messages, err = in.readTranscriptPage(rctx, req)
		}
		rcancel()

		in.mu.Lock()
		if !in.searchMatchesLocked(gen, query) {
			in.mu.Unlock()
			return
		}
		if in.lt.tr.pageIsStale(req) {
			in.finishSearchWorkerLocked(gen)
			in.mu.Unlock()
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				in.lt.transcriptPageFailed()
			}
			in.finishSearchWorkerLocked(gen)
			in.mu.Unlock()
			return
		}
		if req.fill != nil {
			in.lt.transcriptFilled()
		} else {
			in.lt.transcriptApplyPage(req, messages)
		}
		if _, searching := in.lt.transcriptHistorySearch(); !searching {
			in.finishSearchWorkerLocked(gen)
			in.mu.Unlock()
			return
		}
		in.mu.Unlock()
	}
}

const ownTurnDeadline = 300 * time.Millisecond

func awaitOwnTurn(prompt string, own, none <-chan struct{}) bool {
	if strings.TrimSpace(prompt) == "" {
		return true
	}
	t := time.NewTimer(ownTurnDeadline)
	defer t.Stop()
	select {
	case <-own:
		return true
	case <-none:
		return false
	case <-t.C:
		return false
	}
}

func pageCarriesInquiry(p aria.Page, prompt string) bool {
	want := strings.TrimSpace(prompt)
	if want == "" {
		return false
	}
	for _, part := range p.Parts {
		if strings.TrimSpace(part.Inquiry) == want {
			return true
		}
	}
	return false
}

func recentContext(ctx context.Context, fcli transcriptReadClient, cursor int) aria.Page {
	rctx, rcancel := context.WithTimeout(ctx, recentContextTimeout)
	defer rcancel()
	r, err := fcli.ReadBefore(rctx, aria.Anchor{Turn: recentCursor}, wireBudget(recentContextMessages))
	if err != nil {
		return aria.Page{}
	}
	history := aria.Page{More: r.More}
	for _, part := range r.Parts {
		if part.Sealed && int(part.ID) <= cursor {
			history.Parts = append(history.Parts, part)
		}
	}
	return history
}

const wireBytesPerMessage = 4096

func wireBudget(messages int) int {
	if messages <= 0 {
		return 0
	}
	return messages * wireBytesPerMessage
}

func (in *interactiveInput) historyFetcher() aria.Fetcher {
	gen := atomic.LoadUint64(&in.subjectGen)
	return func(ctx context.Context, before aria.Anchor, limit int) (aria.Page, error) {
		if atomic.LoadUint64(&in.subjectGen) != gen {
			return aria.Page{}, errSubjectChanged
		}
		read := mark.Span("hop.read", "kind", "history", "at", before.Turn)
		r, err := in.fcli.ReadBefore(ctx, before, wireBudget(limit))
		if atomic.LoadUint64(&in.subjectGen) != gen {
			read("parts", 0, "err", true, "stale", true)
			return aria.Page{}, errSubjectChanged
		}
		read("parts", len(r.Parts), "err", err != nil)
		return r, err
	}
}

var errSubjectChanged = errors.New("the transcript changed subject while this read was in flight")

func (in *interactiveInput) readTranscriptPage(ctx context.Context, req transcriptPageRequest) (aria.Page, error) {
	defer mark.Span("hop.read", "kind", "page", "seek", int(req.seek))()
	if req.seek == seekForward {
		return in.fcli.Read(ctx, req.at, 0)
	}
	if req.seek == seekBackward {
		return in.fcli.ReadBefore(ctx, req.at, 0)
	}
	return in.fcli.ReadBefore(ctx, req.at, wireBudget(req.limit))
}

func (in *interactiveInput) searchMatchesLocked(gen uint64, query string) bool {
	current, searching := in.lt.transcriptHistorySearch()
	return gen == in.searchGen && in.searchCancel != nil &&
		in.lt.transcriptActive() && searching &&
		query == in.searchQuery && query == current
}

func (in *interactiveInput) finishSearchWorkerLocked(gen uint64) {
	if gen != in.searchGen {
		return
	}
	in.searchCancel = nil
	in.searchQuery = ""
	in.searchDone = nil
}

func (in *interactiveInput) cancelTranscriptSearchLocked() {
	in.lt.tr.dropRepeat()
	if in.searchCancel != nil {
		in.searchCancel()
		in.searchCancel = nil
		in.searchQuery = ""
		in.searchDone = nil
		in.searchGen++
	}
	if in.lt.transcriptSearchingHistory() {
		in.lt.transcriptPageFailed()
	}
}

func (in *interactiveInput) cancelTranscriptSearch() {
	in.mu.Lock()
	in.cancelTranscriptSearchLocked()
	in.mu.Unlock()
}

func startPagerClock(mu *renderLock, lt *livelogTurn, current func() *interactiveInput) func() {
	metricsEvery := max(spinnerFPS/metricsPollHz, 1) * 4
	n := 0
	tick := func() {
		n++
		mu.Lock()
		lt.tick()
		in := current()
		mu.Unlock()
		if in == nil {
			return
		}
		if n%metricsEvery == 0 {
			in.seedMetrics(in.subjectGeneration())
			in.reseedIfEmpty()
		}
	}
	if ls := activeLockstep; ls != nil {
		return ls.animate(tick)
	}
	return clk.Every(time.Second/spinnerFPS, tick)
}

func (in *interactiveInput) refreshQueued() {
	goSettled(func() { in.resyncIntrinsic(intrinsicQueue) })
}

type inputGate struct {
	mu     sync.Mutex
	want   bool
	paused chan struct{}
	resume chan struct{}
}

func (g *inputGate) request() (paused <-chan struct{}, resume chan<- struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.want = true
	g.paused = make(chan struct{})
	g.resume = make(chan struct{})
	return g.paused, g.resume
}

func (g *inputGate) park() {
	g.mu.Lock()
	if !g.want {
		g.mu.Unlock()
		return
	}
	g.want = false
	paused, resume := g.paused, g.resume
	g.mu.Unlock()
	close(paused)
	<-resume
}

func (in *interactiveInput) run() {
	defer in.cancelSelectionCopy()
	defer in.cancelTranscriptSearch()
	defer in.forgetQueueDebuts()
	buf := make([]byte, 4096)
	var pending []byte
	for {
		in.gate.park()
		n, err := in.tc.Read(buf)
		if err != nil {
			in.cancel()
			return
		}
		in.readAt = time.Now()
		data := append(pending, buf[:n]...)
		pending = nil
		rest, stop := in.consume(data)
		pending = rest
		if stop {
			return
		}
	}
}

func (in *interactiveInput) consume(data []byte) (pending []byte, stop bool) {
	in.mu.Lock()
	in.lt.beginTranscriptBatch()
	in.mu.Unlock()
	defer func() {
		in.mu.Lock()
		in.lt.endTranscriptBatch()
		if !in.lt.tr.owesKeys() {
			in.lt.tr.keys.forget()
		}
		in.mu.Unlock()
		if in.pageWanted {
			in.pageWanted = false
			in.pageTranscript()
		}
	}()
	i := 0
	for i < len(data) {
		in.mu.Lock()
		mode := in.lt.transcriptMode()
		active := in.lt.transcriptActive()
		in.mu.Unlock()
		if active {
			if text, consumed, ok, need := parseBracketedPaste(data[i:]); need {
				pending = append(pending, data[i:]...)
				break
			} else if ok {
				i += consumed
				in.mu.Lock()
				in.lt.tr.pasteText(text)
				in.mu.Unlock()
				continue
			}
		}
		if active {
			if ev, consumed, ok, need := ldmouse.Parse(data[i:]); need {
				pending = append(pending, data[i:]...)
				break
			} else if ok {
				i += consumed
				in.mu.Lock()
				waiting := in.lt.tr.pitPending()
				in.mu.Unlock()
				if waiting {
					continue
				}
				delta := 0
				switch ev.Button {
				case ldmouse.WheelUp:
					delta = -3
				case ldmouse.WheelDown:
					delta = 3
				case ldmouse.Left:
					if ev.Pressed {
						in.clickTranscript(ev)
					}
				}
				if delta != 0 {
					in.mu.Lock()
					in.cancelTranscriptSearchLocked()
					in.lt.transcriptScroll(delta)
					in.mu.Unlock()
					in.pageWanted = true
				}
				continue
			}
		}
		var ev keyEvent
		if key, consumed, ok, need := parseModifiedKey(data[i:]); need {
			pending = append(pending, data[i:]...)
			break
		} else if ok {
			i += consumed
			if letter, isCtrl := ctrlChordLetter(key); isCtrl && ctrlChordBoundIn(mode, letter) {
				ev = keyEvent{ctrl: letter, shift: key.shift, alt: key.alt, mode: mode}
			} else if key.ctrl && key.code == 0x0d && metaBoundIn(mode, 0x0d) {
				ev = keyEvent{meta: 0x0d, alt: true, mode: mode}
			} else if m, isMeta := metaKey(key); isMeta && (metaBoundIn(mode, m) || metaOpens(m)) {
				ev = keyEvent{meta: m, shift: key.shift, alt: true, mode: mode}
			} else {
				b, representable := key.asByte()
				if !representable {
					continue
				}
				if in.coalesceNewline(b) {
					continue
				}
				ev = keyEvent{b: b, mode: mode}
			}
		} else if data[i] == 0x1b {
			if ec, en := consumeEscapeSequence(data[i:]); en {
				pending = append(pending, data[i:]...)
				break
			} else if ec > 0 {
				seq := data[i : i+ec]
				i += ec
				in.lastNL = 0
				key, ok := navKeyFor(seq)
				if !ok {
					continue
				}
				if m, isMeta := metaForCtrlArrow(key); isMeta && metaBoundIn(mode, m) {
					ev = keyEvent{meta: m, alt: true, mode: mode}
				} else {
					ev = keyEvent{nav: key.nav, shift: key.shift, alt: key.alt, mode: mode}
				}
			} else if m, isMeta := metaEscapePrefix(data[i:], mode); isMeta {
				i += 2
				in.lastNL = 0
				ev = keyEvent{meta: m, alt: true, mode: mode}
			} else {
				b := data[i]
				i++
				if in.coalesceNewline(b) {
					continue
				}
				ev = keyEvent{b: b, mode: mode}
			}
		} else {
			b := data[i]
			i++
			if in.coalesceNewline(b) {
				continue
			}
			ev = keyEvent{b: b, mode: mode}
		}
		if mark.Enabled() {
			mark.Mark("key", "chord", ev.chord().String(), "mode", int(ev.mode))
		}
		if ev.mode == modeIncipit && opensTranscript(ev) {
			in.enterTranscript()
			in.mu.Lock()
			ev.mode = in.lt.transcriptMode()
			in.mu.Unlock()
		}
		in.mu.Lock()
		if in.lt.tr.active {
			in.lt.tr.keys.arrived(in.readAt, time.Now())
		}
		var armed *keyBinding
		awaiting := in.lt.tr.awaiting
		if in.lt.tr.pending != "" && !awaiting {
			if armed = in.lt.tr.prefixed(ev); armed == nil {
				in.lt.tr.pending, in.lt.tr.count = "", 0
			}
		}
		in.mu.Unlock()
		var act inputFunc
		switch {
		case awaiting:
			act = inputAct.input(modeConfirm, ev)
		case armed != nil && armed.input != nil:
			in.mu.Lock()
			in.lt.tr.pending = ""
			in.mu.Unlock()
			act = armed.input
		case armed == nil:
			act = inputAct.input(ev.mode, ev)
		}
		if act != nil {
			in.mu.Lock()
			in.lt.tr.takeCount()
			in.mu.Unlock()
			if act(in, ev) == keyStop {
				return pending, true
			}
			in.mu.Lock()
			in.lt.tr.keyCount = 0
			in.mu.Unlock()
			continue
		}
		if ev.mode != modeIncipit {
			in.mu.Lock()
			in.cancelTranscriptSearchLocked()
			in.lt.transcriptDispatch(ev)
			in.mu.Unlock()
			in.pageWanted = true
		}
	}
	return pending, false
}

func inputInterrupt(in *interactiveInput, ev keyEvent) keyVerdict {
	if ev.mode != modeIncipit {
		in.mu.Lock()
		in.cancelTranscriptSearchLocked()
		plan, selected := in.lt.transcriptSelectionPlan()
		if selected && in.copyFailed &&
			in.copyFailedLo == plan.lo && in.copyFailedHi == plan.hi {
			in.copyFailed = false
			in.lt.clearTranscriptSelection()
			in.mu.Unlock()
			in.cancelSelectionCopy()
			in.cancel()
			return keyStop
		}
		if selected && in.copyCancel != nil {
			in.copyCancel()
			in.copyCancel = nil
			in.copyGen++
			in.copyFailed = true
			in.copyFailedLo, in.copyFailedHi = in.copyPlan.lo, in.copyPlan.hi
			in.copyPlan = selectionCopyPlan{}
			in.mu.Unlock()
			return keyHandled
		}
		if selected {
			copyCtx, copyCancel := context.WithTimeout(context.Background(), 30*time.Second)
			in.copyGen++
			gen := in.copyGen
			in.copyCancel = copyCancel
			in.copyPlan = plan
			in.copyFailed = false
			in.mu.Unlock()
			go in.copySelection(copyCtx, copyCancel, gen, plan)
			return keyHandled
		}
		in.mu.Unlock()
	}
	in.cancelTranscriptSearch()
	in.cancelSelectionCopy()

	if in.hangup == nil {
		in.cancel()
		return keyStop
	}
	in.mu.Lock()
	already := in.interrupting
	in.interrupting = true
	in.mu.Unlock()
	if already {
		in.cancel()
		return keyStop
	}
	in.mu.Lock()
	in.lt.report("interrupting")
	in.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := in.hangup.Hangup(ctx, rpc.QueueKeep)
		if err == nil && !resp.Stopped {
			in.cancel()
			return
		}
		if err != nil {
			in.mu.Lock()
			in.lt.reportError("interrupt failed: " + err.Error())
			in.mu.Unlock()
			in.cancel()
		}
	}()
	return keyHandled
}

func inputHangUp(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.hangUp(rpc.QueueKeep)
}

func inputHangUpDrop(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.hangUp(rpc.QueueClear)
}

func (in *interactiveInput) hangUp(disposition rpc.QueueDisposition) keyVerdict {
	if in.hangup == nil {
		in.mu.Lock()
		in.lt.report("nothing to interrupt")
		in.mu.Unlock()
		return keyHandled
	}
	in.mu.Lock()
	in.lt.report("interrupting")
	in.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := in.hangup.Hangup(ctx, disposition)
		in.mu.Lock()
		defer in.mu.Unlock()
		switch {
		case err != nil:
			in.lt.reportError("interrupt failed: " + err.Error())
		case resp.Cleared && len(resp.Queue) > 0:
			in.lt.showDropped(resp.Queue)
		case resp.Stopped:
			in.lt.report("interrupted")
		default:
			in.lt.report("nothing to interrupt")
		}
	}()
	return keyHandled
}

func inputLeavePit(in *interactiveInput, ev keyEvent) keyVerdict {
	in.mu.Lock()
	tr := in.lt.tr
	open := tr.pit.open() || tr.headFocused()
	if open {
		panelDismiss(tr)
		in.lt.render()
	}
	in.mu.Unlock()
	if open {
		return keyHandled
	}
	return inputDisconnect(in, ev)
}

func inputDisconnect(in *interactiveInput, _ keyEvent) keyVerdict {
	in.cancelTranscriptSearch()
	in.cancelSelectionCopy()
	select {
	case in.disconnectCh <- struct{}{}:
	default:
	}
	return keyStop
}

func inputEnterTranscript(in *interactiveInput, _ keyEvent) keyVerdict {
	in.cancelTranscriptSearch()
	in.enterTranscript()
	return keyHandled
}

func inputToggleMore(in *interactiveInput, _ keyEvent) keyVerdict {
	in.mu.Lock()
	in.cancelTranscriptSearchLocked()
	in.set.more = !in.set.more
	in.lt.status.setMore(in.set.more)
	in.lt.tr.trustScreen = true
	in.lt.render()
	in.mu.Unlock()
	return keyHandled
}

func inputToggleSticky(in *interactiveInput, _ keyEvent) keyVerdict {
	in.mu.Lock()
	in.set.sticky = !in.set.sticky
	in.lt.render()
	in.mu.Unlock()
	return keyHandled
}

func inputQuestionNext(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.travelKey(1, in.lt.transcriptJumpQuestion)
}

func inputQuestionPrev(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.travelKey(-1, in.lt.transcriptJumpQuestion)
}

func inputTypedNext(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.travelKey(1, in.jumpTyped)
}

func inputTypedPrev(in *interactiveInput, _ keyEvent) keyVerdict {
	return in.travelKey(-1, in.jumpTyped)
}

func (in *interactiveInput) jumpTyped(delta int) { in.jumpTypedBy("", delta) }

func (in *interactiveInput) jumpTypedBy(sender string, delta int) {
	in.lt.tr.dukeTitle, in.lt.tr.typedBy = "", sender
	if in.bound != nil {
		if title := in.bound.Shown().Lookup(rpc.DukeTitleKey); title != nil {
			in.lt.tr.dukeTitle = rpc.SanitizeLabel(*title)
		}
	}
	in.lt.transcriptJumpTyped(delta)
}

func (in *interactiveInput) travel(delta int, travel func(int)) (mustRead bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if tr := in.lt.tr; tr.again != nil {
		tr.dropped = tr.again
	}
	in.cancelTranscriptSearchLocked()
	travel(delta)
	return in.lt.tr.jump != nil
}

func (in *interactiveInput) travelKey(delta int, travel func(int)) keyVerdict {
	in.pageWanted = in.travel(delta, travel)
	return keyHandled
}

func inputYank(in *interactiveInput, ev keyEvent) keyVerdict {
	if ev.mode != modeIncipit {
		in.mu.Lock()
		if in.lt.tr.box == boxComposer && in.lt.tr.composerMode == composerNormal {
			text, ok := in.lt.tr.composerYankText()
			if !ok {
				in.lt.tr.setCommandNoteAt("nothing to copy", alertError)
				in.lt.tr.render()
				in.mu.Unlock()
				return keyHandled
			}
			in.lt.tr.noteYank(text)
			in.lt.tr.render()
			in.mu.Unlock()
			in.tc.SetClipboard(text)
			return keyHandled
		}
		if row, ok := in.lt.tr.pit.selected(); ok {
			if text := row.yankText(); text != "" {
				in.lt.tr.noteYank(text)
				in.mu.Unlock()
				in.tc.SetClipboard(text)
				return keyHandled
			}
		}
		if in.lt.tr.visual.active() {
			text := in.lt.tr.visualText()
			if !in.lt.tr.visual.highlighted() || text == "" {
				in.lt.tr.setCommandNoteAt("no highlight (v or V at the cursor to start one)", alertError)
				in.lt.tr.render()
				in.mu.Unlock()
				return keyHandled
			}
			in.lt.tr.noteYank(text)
			in.lt.tr.render()
			in.mu.Unlock()
			in.tc.SetClipboard(text)
			return keyHandled
		}
		plan, selected := in.lt.transcriptSelectionPlan()
		if selected && in.copyCancel != nil {
			in.mu.Unlock()
			return keyHandled
		}
		if selected {
			copyCtx, copyCancel := context.WithTimeout(context.Background(), 30*time.Second)
			in.copyGen++
			gen := in.copyGen
			in.copyCancel = copyCancel
			in.copyPlan = plan
			in.mu.Unlock()
			go in.copySelection(copyCtx, copyCancel, gen, plan)
			return keyHandled
		}
		in.mu.Unlock()
	}
	in.mu.Lock()
	name := ariaName(in.figaroID)
	if ev.mode != modeIncipit {
		in.lt.tr.noteYank(name)
		in.lt.tr.render()
	}
	in.mu.Unlock()
	in.tc.SetClipboard(name)
	return keyHandled
}

func inputYankID(in *interactiveInput, ev keyEvent) keyVerdict {
	in.mu.Lock()
	id, name := in.figaroID, ariaName(in.figaroID)
	if ev.mode != modeIncipit {
		if row, ok := in.lt.tr.pit.selected(); ok && row.aria != "" {
			id, name = row.aria, cmp.Or(row.yank, ariaName(row.aria))
		}
		in.lt.tr.setCommandNote("yanked the id of " + name)
		in.lt.tr.render()
	}
	in.mu.Unlock()
	in.tc.SetClipboard(id)
	return keyHandled
}

func inputYankCoordinate(in *interactiveInput, _ keyEvent) keyVerdict {
	in.mu.Lock()
	token, note, err := in.lt.tr.visualCoordinate()
	switch {
	case err != "":
		in.lt.tr.setCommandNoteAt("range: "+err, alertError)
	case note != "":
		in.lt.tr.setCommandNote("yanked " + token + " (" + note + ")")
	default:
		in.lt.tr.setCommandNote("yanked " + token)
	}
	in.lt.tr.render()
	in.mu.Unlock()
	if err == "" {
		in.tc.SetClipboard(token)
	}
	return keyHandled
}

func inputSelectNext(in *interactiveInput, ev keyEvent) keyVerdict {
	return in.selectNodeKey(1, ev)
}

func inputSelectPrev(in *interactiveInput, ev keyEvent) keyVerdict {
	return in.selectNodeKey(-1, ev)
}

func (in *interactiveInput) selectNodeKey(delta int, ev keyEvent) keyVerdict {
	in.mu.Lock()
	in.cancelTranscriptSearchLocked()
	if ev.shift {
		in.lt.transcriptJumpQuestion(delta)
	} else {
		in.lt.transcriptSelect(delta, ev.alt)
	}
	in.mu.Unlock()
	in.pageWanted = true
	return keyHandled
}

func (in *interactiveInput) clickTranscript(ev ldmouse.Event) {
	row := ev.Y - 1
	acted := false
	in.mu.Lock()
	if in.lt.transcriptClickable(row) {
		in.cancelTranscriptSearchLocked()
		acted = in.lt.transcriptClick(row, ev.Shift())
	}
	in.mu.Unlock()
	if acted {
		in.pageWanted = true
	}
}

func (in *interactiveInput) copySelection(ctx context.Context, cancel context.CancelFunc, gen uint64, plan selectionCopyPlan) {
	text, err := selectionText(plan, transcriptPageSize, func(at aria.Anchor, limit int) (aria.Page, error) {
		return in.fcli.ReadBefore(ctx, at, wireBudget(limit))
	})
	cancel()
	in.mu.Lock()
	if gen != in.copyGen {
		in.mu.Unlock()
		return
	}
	in.copyCancel = nil
	in.copyPlan = selectionCopyPlan{}
	current, active := in.lt.transcriptSelectionPlan()
	if err == nil && active && current.lo == plan.lo && current.hi == plan.hi {
		in.lt.clearTranscriptSelection()
	}
	if err == nil {
		in.copyFailed = false
		in.lt.tr.noteYank(text)
		in.tc.SetClipboard(text)
	} else {
		in.copyFailed = true
		in.copyFailedLo, in.copyFailedHi = plan.lo, plan.hi
		in.lt.tr.setCommandNoteAt("yank failed: "+err.Error(), alertError)
	}
	in.lt.render()
	in.mu.Unlock()
}

func (in *interactiveInput) cancelSelectionCopy() {
	in.mu.Lock()
	if in.copyCancel != nil {
		in.copyCancel()
		in.copyCancel = nil
		in.copyPlan = selectionCopyPlan{}
		in.copyGen++
	}
	in.mu.Unlock()
}

func (in *interactiveInput) coalesceNewline(b byte) bool {
	if (b == 0x0d || b == 0x0a) && in.lastNL != 0 && in.lastNL != b {
		in.lastNL = 0
		return true
	}
	if b == 0x0d || b == 0x0a {
		in.lastNL = b
	} else {
		in.lastNL = 0
	}
	return false
}

func dimRule() string { return term.Dim(strings.Repeat(glyph.RuleSingle, termWidth())) }

func endSession(w io.Writer) {
	fmt.Fprint(w, "\r"+cursorShow+autowrapOn)
}

func termWidth() int {
	if w := term.Width(); w > 0 {
		return w
	}
	return 80
}

const metricsPollHz = 2
