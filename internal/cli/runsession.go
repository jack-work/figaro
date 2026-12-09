package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jack-work/figaro/internal/mark"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	ldmouse "github.com/jack-work/figaro/internal/livelog/render/mouse"
	"github.com/jack-work/figaro/internal/tape"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk"
	"github.com/jack-work/figaro/sdk/aria"
)

type sessionOpts struct {
	figaroID string
	ep       sdk.Addr
	loaded   *config.Loaded
	set      renderSettings

	prompt string
	dress  dressing

	acli          *sdk.Angelus
	tape          *tape.Writer
	end           <-chan struct{}
	startedAt     time.Time
	formPit       bool
	formIntrinsic string
	ownsSubject   bool
	signals       bool
	window        int
}

func runSession(ctx context.Context, cancel context.CancelFunc, opt sessionOpts) {
	defer reportUnansweredPitEdits(stderrw)
	atExit(func() { reportUnansweredPitEdits(stderrw) })
	defer reportUnsentHeld(stderrw)
	atExit(func() { reportUnsentHeld(stderrw) })
	startedAt := opt.startedAt
	if startedAt.IsZero() {
		startedAt = clk.Now()
	}
	status := newSessionStatus(opt.figaroID, startedAt)
	status.setMore(opt.set.more)

	if opt.signals {
		var sigCancel context.CancelFunc
		ctx, sigCancel = signal.NotifyContext(ctx, os.Interrupt)
		defer sigCancel()
	}

	width, height := term.Width(), term.Height()
	if width <= 0 {
		width = 80
	}
	var lt *livelogTurn
	var bookendFn func() []string
	if opt.loaded.StatusLine() {
		bookendFn = func() []string { return bookendLines(lt.status) }
	}
	set := opt.set
	lt = newLivelogTurn(os.Stdout, width, height, &set, opt.figaroID, startedAt, status, bookendFn, dimRule)
	defer teeSlogInto(lt.tr.notes)()
	if in := opt.loaded; in != nil {
		lt.tr.setNoticeTTL(in.NoticeTTL())
	}
	tc := term.NewClient()

	fmt.Fprint(os.Stdout, autowrapOff+cursorHide)
	defer endSession(os.Stdout)
	restoreWrap := sync.OnceFunc(term.ArmDeferredWrap())
	defer restoreWrap()
	atExit(restoreWrap)
	defer lt.leaveTranscript()
	lt.openRule()

	var mu renderLock
	doneCh := make(chan struct{}, 1)
	disconnectCh := make(chan struct{}, 1)

	atExit(func() {
		if mu.TryLock() {
			defer mu.Unlock()
		}
		lt.leaveTranscript()
		endSession(os.Stdout)
	})
	defer armTermination()()

	lt.setRenderLock(&mu)
	if activeLockstep == nil {
		defer watchRenderLock(&mu)()
	}
	defer armFreezeSignals()()
	defer markMemory(&mu, lt, time.Second)()

	if opt.prompt != "" {
		lt.holdFrames()
	}

	in := &interactiveInput{
		tc: tc, lt: lt, mu: &mu, set: &set,
		figaroID: opt.figaroID, cancel: cancel, life: ctx, disconnectCh: disconnectCh,
		acli: opt.acli, loaded: opt.loaded, tap: tapeTap(opt.tape),
		ownsSubject: opt.ownsSubject, subjectDead: make(chan struct{}, 1), replaying: opt.end != nil,
		recordedWindow: opt.window,
		prompt:         opt.prompt, dress: opt.dress, sendCursor: -1, doneCh: doneCh,
		watchInquiry: opt.prompt != "",
		ownTurn:      make(chan struct{}), noTurn: make(chan struct{}),
		startInline: opt.prompt != "" && !set.listen,
		intrinsics:  newIntrinsicMirrors(),
		catalog:     &formMirror{},
	}
	in.visits = in.startVisits(ctx)
	if in.replaying {
		in.tape = opt.ep
	}
	trackHeld(&in.held)
	defer func() {
		if in.ownsSubject && in.subject != nil {
			in.subject.Close()
		}
	}()

	in.lt.setCatchUp(in.pagerCatchUp)
	if err := in.retarget(ctx, opt.figaroID, opt.ep); err != nil {
		die("%s", err)
	}

	in.followCatalog()
	defer startPagerClock(&mu, lt, func() *interactiveInput { return in })()

	onResize := func(w, h int) {
		mu.Lock()
		lt.resize(w, h)
		lt.tr.completeRows()
		mu.Unlock()
	}
	if activeLockstep == nil {
		settleResize := func(w, h int) {
			mu.Lock()
			lt.resize(w, h)
			spawn := lt.wantBackfill()
			mu.Unlock()
			if spawn {
				go lt.backfillRows(&mu)
			}
		}
		quiet := newResizeDebounce(resizeQuiet, resizeMaxWait, settleResize)
		defer quiet.Stop()
		defer tc.OnResize(quiet.Event)()
	}

	if tc.Interactive() {
		if restore, err := tc.MakeRaw(); err == nil {
			restoreOnce := sync.OnceFunc(restore)
			defer restoreOnce()
			pagerHoldsTerminal.Store(true)
			defer pagerHoldsTerminal.Store(false)
			atExit(restoreOnce)
			fmt.Fprint(os.Stdout, enableModifiedKeyReporting+enableBracketedPaste)
			defer fmt.Fprint(os.Stdout, disableModifiedKeyReporting+disableBracketedPaste)
			defer os.Stdout.WriteString(ldmouse.Disable)
			in.suspendTerm = func() {
				fmt.Fprint(os.Stdout, ldmouse.Disable+disableModifiedKeyReporting+disableBracketedPaste+altScreenOff+cursorShow+autowrapOn)
				restore()
			}
			in.resumeTerm = func() {
				if _, err := tc.MakeRaw(); err != nil {
					fmt.Fprintf(os.Stderr, "figaro: raw mode: %v\n", err)
				}
				fmt.Fprint(os.Stdout, autowrapOff+cursorHide+altScreenOn+ldmouse.Enable+enableModifiedKeyReporting+enableBracketedPaste)
			}
			if opt.formPit {
				go func() {
					in.enterFormPager()
					in.openLive("form show", formAddress(opt.figaroID, opt.formIntrinsic), true)
				}()
			} else if set.listen && opt.prompt != "" {
				in.enterTranscript()
			}
			go in.run()
		} else {
			fmt.Fprintf(os.Stderr, "figaro: terminal input disabled: enter raw mode: %v\n", err)
		}
	}

	if ls := activeLockstep; ls != nil {
		ls.attach(&lockstepSession{mu: &mu, lt: lt, resize: onResize})
	}

	if opt.prompt != "" {
		in.sendPrompt(ctx)
	}

	locked := func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		fn()
	}
	select {
	case <-doneCh:
		var failed bool
		locked(func() { failed = in.turnFailed })
		if failed {
			exitNow(exitTurnFailed)
		}
	case <-opt.end:
		locked(func() { lt.finishTurn("") })
	case <-disconnectCh:
		var failed bool
		locked(func() { lt.abandon(turnStatusDisconnected); failed = in.turnFailed })
		if failed {
			exitNow(exitTurnFailed)
		}
	case <-in.subjectDead:
		locked(func() { lt.abandon(turnStatusError) })
		if opt.prompt != "" {
			exitNow(exitTurnFailed)
		}
	case <-ctx.Done():
		in.interruptAndLeave(&mu, doneCh)
	}
}

func (in *interactiveInput) sendPrompt(ctx context.Context) {
	catchUp := in.tc.Interactive() && !in.set.listen

	qua := mark.Span("submit.qua", "to", in.figaroID, "len", len(in.prompt))
	cursor, active, qerr := quaWith(ctx, in.subject, in.dress.request(in.prompt))
	qua("active", active, "err", qerr != nil)
	if qerr != nil {
		dieWithClosure(qerr, "prompt: %s", qerr)
	}
	in.mu.Lock()
	in.sendCursor = cursor
	in.lt.status.beginTurn()
	in.mu.Unlock()

	joined := active && in.tc.Interactive()
	if joined {
		in.enterTranscript()
	}

	var fetched aria.Page
	if catchUp && !joined && !awaitOwnTurn(in.prompt, in.ownTurn, in.noTurn) {
		fetched = recentContext(ctx, in.subject, cursor)
	}
	in.mu.Lock()
	in.watchInquiry = false
	in.lt.openInline(fetched)
	in.mu.Unlock()
}

func (in *interactiveInput) interruptAndLeave(mu *renderLock, doneCh <-chan struct{}) {
	mu.Lock()
	wasRunning := in.lt.status.turnRunning()
	mu.Unlock()
	if !wasRunning {
		return
	}
	mu.Lock()
	in.lt.report("interrupting")
	mu.Unlock()

	intCtx, intCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if cli := in.aria(); cli != nil {
		_ = cli.Interrupt(intCtx)
	}
	intCancel()
	select {
	case <-doneCh:
	case <-in.subjectDead:
	case <-time.After(3 * time.Second):
		mu.Lock()
		in.lt.abandon(turnStatusInterrupted)
		mu.Unlock()
	}
	mu.Lock()
	in.lt.report("interrupted")
	mu.Unlock()
	if code := interruptExit(true); code != 0 {
		exitNow(code)
	}
}

func (in *interactiveInput) turnFrame(params json.RawMessage) {
	var r aria.Page
	if json.Unmarshal(params, &r) != nil {
		return
	}
	if in.watchInquiry && pageCarriesInquiry(r, in.prompt) {
		in.watchInquiry = false
		in.ownOnce.Do(func() { close(in.ownTurn) })
	}
	if mark.Enabled() {
		live, nodes := 0, 0
		for _, p := range r.Parts {
			if p.Live != nil {
				live++
				nodes += len(p.Live.Nodes)
			}
		}
		mark.Mark("aria.frame", "bytes", len(params), "parts", len(r.Parts), "live", live, "deltas", nodes)
	}
	submitFrame(in.figaroID, r)
	in.lt.apply(r)
	if !in.lt.tr.active {
		submitPainted(in.figaroID)
	}
}

func (in *interactiveInput) turnDone(params json.RawMessage) {
	var d rpc.DoneEntry
	_ = json.Unmarshal(params, &d)

	failed := strings.HasPrefix(d.Reason, "error:")
	if failed {
		in.noOnce.Do(func() { close(in.noTurn) })
		if hint, ok := authFailureHint(d.Reason); ok {
			in.lt.reportError(hint)
		} else {
			in.lt.reportError(d.Reason)
		}
		if in.prompt != "" && in.sendCursor >= 0 {
			in.turnFailed = true
		}
		if in.prompt == "" {
			in.offerLoginLocked(d.Reason)
		}
	}
	in.lt.finishTurn(d.Reason)
	if in.prompt == "" {
		return
	}
	idle := d.Idle == nil || *d.Idle
	if in.sendCursor < 0 || !idle {
		return
	}
	if in.lt.inTranscript() {
		return
	}
	select {
	case in.doneCh <- struct{}{}:
	default:
	}
}
