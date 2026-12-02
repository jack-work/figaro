package cli

import (
	"strconv"
	"strings"
)

func focusTranscriptKey(t *transcript) {
	switch {
	case t.focused != focusTranscript && (t.pit.open() || t.head.open):
		t.focused = focusTranscript
	case t.pit.open():
		t.focused = focusPit
	case t.head.open:
		t.focused = focusHead
	}
}

// mode is derived from the pit identity (pitid.go); the dispatch order is the
// order here.
func (t *transcript) mode() keyMode {
	if !t.active {
		return modeIncipit
	}
	// A box outranks the selection: the line owns the keyboard while the
	// highlight stays.
	if t.visual.active() && !t.inSearch && !t.boxOpen() {
		return modeVisual
	}
	// The drawer's sub-mode is asked after openPit: a search box or ':' line
	// over it outranks it.
	open := t.openPit()
	if open == pitComposer && t.composerMode == composerNormal {
		return modeComposer
	}
	if t.headFocused() && (open == pitNothing || open.keys() == modePanel) {
		return modeList
	}
	if k := open.keys(); k == modePanel && t.listMode() {
		return modeList
	}
	return open.keys()
}

func (t *transcript) openPit() pitID {
	switch {
	case t.confirm != nil:
		return pitConfirm
	case t.inSearch:
		return pitSearch
	case t.box == boxCommand:
		return pitCommand
	case t.box == boxComposer:
		return pitComposer
	case t.box == boxAsk && t.ask != nil && t.ask.pit != "":
		return t.ask.pit
	case t.box == boxAsk:
		return pitAsk
	case t.pit.open():
		return t.pit.id
	default:
		return pitNothing
	}
}

// The pager never self-exits: Ctrl-D / Ctrl-C are handled at the input loop; q and
// Ctrl-T are inert here.
func (t *transcript) key(b byte) { t.dispatch(keyEvent{b: b}) }

// Up and k are one action bound twice; a nav key is never translated back into a byte.
func (t *transcript) navMotion(n navKey) { t.dispatch(keyEvent{nav: n}) }

func (t *transcript) dispatch(ev keyEvent) {
	if t.pitPending() {
		t.awaitInput = append(t.awaitInput, awaitedInput{key: ev})
		return
	}
	t.held = false
	if t.pending != "" {
		t.count = 0
		bd := t.prefixed(ev)
		t.pending = ""
		if bd != nil && bd.pager != nil {
			bd.pager(t)
			t.render()
			return
		}
	}
	switch t.mode() {
	case modeConfirm:
		// The question owns the keyboard: a key with no row must not reach
		// the pager underneath.
		if act := pagerAct.pager(modeConfirm, ev); act != nil {
			act(t)
		}
		return
	case modeSearch:
		if ev.nav != navNone {
			return
		}
		if act := pagerAct.pager(modeSearch, ev); act != nil {
			act(t)
		} else {
			t.searchLiteral(ev.b)
		}
		t.render()
		return
	case modeBox:
		// Arrows are live here (history, motions); one with no row is
		// swallowed rather than scrolling the transcript.
		if ev.nav != navNone {
			if act := pagerAct.pager(modeBox, ev); act != nil {
				act(t)
				t.render()
			}
			return
		}
		if act := pagerAct.pager(modeBox, ev); act != nil {
			act(t)
		} else {
			t.boxLiteral(ev.b)
		}
		t.render()
		return
	case modeComposer:
		// The drawer owns the keyboard: a key with no row is inert.
		if act := pagerAct.pager(modeComposer, ev); act != nil {
			act(t)
			t.render()
		}
		return
	case modeVisual:
		// The selection owns the keyboard: a key with no row is inert.
		if act := pagerAct.pager(modeVisual, ev); act != nil {
			act(t)
			t.render()
		}
		return
	case modeList:
		if t.takeCountDigit(ev) {
			t.render()
			return
		}
		if t.viewTakesKey(ev) {
			t.render()
			return
		}
		if act := pagerAct.pager(modeList, ev); act != nil && !unclaimedViewKey(modeList, ev) {
			act(t)
			t.render()
			return
		}
		if t.headFocused() {
			t.collapseHead()
			break
		}
		if unboundOnPurpose(modeList, ev) {
			return
		}
		t.closePanels()
	case modePanel:
		if t.focused == focusTranscript && !pitCancels(ev) {
			break
		}
		if t.viewTakesKey(ev) {
			t.render()
			return
		}
		if act := pagerAct.pager(modePanel, ev); act != nil && !unclaimedViewKey(modePanel, ev) {
			act(t)
			t.render()
			return
		}
		if unboundOnPurpose(modePanel, ev) {
			return
		}
		t.closePanels()
	}
	if act := pagerAct.pager(modeTranscript, ev); act != nil {
		act(t)
	}
	if !t.boxOpen() {
		t.jumpNote = ""
	}
	t.render()
}

func pagerLineDown(t *transcript) { t.scroll(1) }
func pagerLineUp(t *transcript)   { t.scrollNotch(-1) }
func pagerHalfDown(t *transcript) { t.scroll(t.h / 2) }
func pagerHalfUp(t *transcript)   { t.scroll(-(t.h / 2)) }

func pagerTail(t *transcript) {
	t.follow = true
	t.resetToTail()
}

// note is the bar's notice, not jumpNote, which the dispatcher's epilogue wipes on
// every key.
func (t *transcript) note(s string) { t.setCommandNote(s) }

func pagerTop(t *transcript) {
	t.stopFollowing()
	t.offset = 0
	t.wantTop = !t.atAriaFloor()
}

func pagerSearchPrompt(t *transcript) {
	t.inSearch, t.query, t.searchDir = true, "", 1
	t.noteSearchFrom()
}

func pagerSearchPromptBack(t *transcript) {
	t.inSearch, t.query, t.searchDir = true, "", -1
	t.noteSearchFrom()
}

func pagerHelpPit(t *transcript) { t.openHelpPit() }

func pagerListPit(t *transcript) { t.runListCommand("ls") }

func pagerListHome(t *transcript) { t.runListCommand("ls --more") }

func pagerListForms(t *transcript) { t.runListCommand("ls " + listFormsArg) }

func pagerRecentPit(t *transcript) { t.runListCommand("recent") }

func (t *transcript) runListCommand(line string) {
	if t.command == nil {
		t.note("this session cannot run commands")
		return
	}
	t.awaitPit()
	t.command(line)
}
func pagerFindNext(t *transcript) { t.findRepeat(1) }
func pagerFindPrev(t *transcript) { t.findRepeat(-1) }
func pagerHelpPanel(t *transcript) {
	t.helpFrom, t.helpAll = t.mode(), false
	t.openHelpPit()
}
func pagerStatusPanel(t *transcript) { t.openStatusPit() }
func pagerQueuedPanel(t *transcript) { t.openQueueFromKey() }

func pagerFormPit(t *transcript) {
	if strings.HasPrefix(string(t.pit.id), string(pitForm)) {
		t.closePanels()
		return
	}
	if t.openForm != nil {
		t.awaitPit()
		t.openForm()
	}
}

func pagerFocusTranscript(t *transcript) { focusTranscriptKey(t) }

func pitCancels(ev keyEvent) bool {
	bd := pagerIndex.lookup(modePanel, ev)
	return bd != nil && bd.action == "cancel"
}

// ^N/^P move the selection of a focused pit, the node selection otherwise.
func pagerSelectNext(t *transcript) { t.selectDown(1) }
func pagerSelectPrev(t *transcript) { t.selectDown(-1) }

func (t *transcript) selectDown(dir int) {
	if p := t.pit.list(); p != nil && p.hasCursor() && t.focused == focusPit {
		t.pit.moveSelection(dir)
		return
	}
	t.selectNode(dir, false)
}

func pagerToggleBlocks(t *transcript) { t.toggleSelectedNodes() }

func pagerToggleBodies(t *transcript) { t.toggleSelectedTools() }

func pagerClearSelection(t *transcript) {
	if t.selection.active {
		t.clearSelection()
	}
}

func pagerVisualChar(t *transcript) { t.pressVisual(visualChar) }
func pagerVisualLine(t *transcript) { t.pressVisual(visualLine) }
func pagerVisualLeave(t *transcript) {
	if t.visual.highlighted() {
		t.visual.kind = visualNone
		return
	}
	t.leaveVisual()
}

func pagerVisualDown(t *transcript)     { t.visualMove(1) }
func pagerVisualUp(t *transcript)       { t.visualMove(-1) }
func pagerVisualLeft(t *transcript)     { t.visualMoveCol(-1) }
func pagerVisualRight(t *transcript)    { t.visualMoveCol(1) }
func pagerVisualHalfDown(t *transcript) { t.visualMove(t.h / 2) }
func pagerVisualHalfUp(t *transcript)   { t.visualMove(-(t.h / 2)) }
func pagerVisualEnd(t *transcript)      { t.visualJump(true) }
func pagerVisualTop(t *transcript)      { t.visualJump(false) }

func pagerVisualWordNext(t *transcript)  { t.visualWord(1, false) }
func pagerVisualWordPrev(t *transcript)  { t.visualWord(-1, false) }
func pagerVisualWordEnd(t *transcript)   { t.visualWord(1, true) }
func pagerVisualRowStart(t *transcript)  { t.visualRowStart() }
func pagerVisualFirstText(t *transcript) { t.visualFirstNonBlank() }
func pagerVisualRowEnd(t *transcript)    { t.visualRowEnd() }
func pagerVisualScreenTop(t *transcript) { t.visualScreen(-1) }
func pagerVisualScreenMid(t *transcript) { t.visualScreen(0) }
func pagerVisualScreenBot(t *transcript) { t.visualScreen(1) }
func pagerVisualParaNext(t *transcript)  { t.visualParagraph(1) }
func pagerVisualParaPrev(t *transcript)  { t.visualParagraph(-1) }

// With a highlight up the box opens holding the range placeholder; the highlight stays.
func pagerVisualCommand(t *transcript) {
	pagerCommandBox(t)
	if _, onComment := t.selectedCommentAddr(); t.visual.highlighted() || onComment {
		t.cmdline.insert(visualRangePlaceholder)
	}
}

// vim's '<,'> without the marks; expanded to the qualified coordinate at submit.
const visualRangePlaceholder = "<,>"

func panelToggleHelp(t *transcript) {
	if !t.showing(pitHelp) {
		t.helpFrom, t.helpAll = t.mode(), false
	}
	t.togglePit(pitHelp, t.openHelpPit)
}

func pagerHelpAll(t *transcript) {
	if !t.showing(pitHelp) {
		return
	}
	t.helpAll = !t.helpAll
	t.pit.replaceRows(t.helpPitRows(), "")
}

func panelToggleStatus(t *transcript) { t.togglePit(pitStatus, t.openStatusPit) }

func panelToggleQueued(t *transcript) { t.togglePit(pitQueue, t.openQueueFromKey) }

// Esc's other meaning (clear the selection) is not reached from here.
func panelDismiss(t *transcript) {
	if t.headFocused() {
		t.collapseHead()
		return
	}
	t.closePanels()
}

func pagerNotifications(t *transcript) { t.togglePit(pitNotifications, t.openNotificationsPit) }

func (t *transcript) prefixed(ev keyEvent) *keyBinding {
	if bd := prefixBinding(t.pending, t.mode(), ev); bd != nil {
		return bd
	}
	return prefixBinding(t.pending, modeTranscript, ev)
}

func pagerClearNote(t *transcript) { t.note("") }

// The transcript does not know what dropping means; it hands the id up, as the ':'
// box hands a line up.
func pagerPitDrop(t *transcript) { t.dropSelected(true) }

func pagerPitDropNow(t *transcript) { t.dropSelected(false) }

type actionView interface {
	TakesAction(name string) bool
}

func (t *transcript) viewTakesKey(ev keyEvent) bool {
	bd := pagerIndex.lookup(t.mode(), ev)
	if bd == nil {
		return false
	}
	live := any(t.pit.live)
	if r, ok := live.(interface{ forRow(id string) *formView }); ok {
		if row, has := t.pit.selected(); has {
			live = r.forRow(row.id)
		}
	}
	v, ok := live.(actionView)
	return ok && v.TakesAction(bd.action)
}

func pagerRestore(t *transcript) { t.pending = "r" }

func pagerViewOnly(*transcript) {}

var viewOnlyActions = map[string]bool{"change-value": true, "notifications-filter": true}

func unclaimedViewKey(mode keyMode, ev keyEvent) bool {
	bd := pagerIndex.lookup(mode, ev)
	return bd != nil && viewOnlyActions[bd.action]
}

func (t *transcript) takeCountDigit(ev keyEvent) bool {
	t.keyCount, t.count = t.count, 0
	if _, ok := t.pit.live.(sortView); !ok || ev.nav != navNone {
		return false
	}
	if ev.b < '0' || ev.b > '9' || ev.b == '0' && t.keyCount == 0 {
		if t.keyCount > 0 {
			t.note("")
		}
		return false
	}
	t.count = min(t.keyCount*10+int(ev.b-'0'), 999)
	t.keyCount = 0
	t.note(strconv.Itoa(t.count))
	return true
}

func pagerSortBy(t *transcript)    { t.sortAtCursor(false) }
func pagerSortReset(t *transcript) { t.sortAtCursor(true) }

func (t *transcript) sortAtCursor(reset bool) {
	t.runSort(sortRequest{count: t.actionCount(), reset: reset})
}

func (t *transcript) runSort(req sortRequest) {
	sv, ok := t.pit.live.(sortView)
	if !ok {
		t.closePanels()
		return
	}
	row, has := t.pit.selected()
	if !has {
		return
	}
	msg := sv.Sort(row.id, req)
	t.pit.refreshLive(t.w)
	t.pit.focus(row.id)
	t.note(msg)
}

func unboundOnPurpose(mode keyMode, ev keyEvent) bool {
	return userUnbound[prefixSlot{"", mode, ev.chord()}]
}
