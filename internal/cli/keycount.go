package cli

import "strconv"

const mostRepeats = 999

type repeatedStep struct {
	step func()
	left int
}

func (t *transcript) typesCount(mode keyMode, ev keyEvent) bool {
	if (inConversation|inPit|inComposer)&(1<<mode) == 0 {
		return false
	}
	if c := ev.chord(); c.kind != chordByte || c.b < '0' || c.b > '9' {
		return false
	}
	if ev.b == '0' && t.count == 0 || digitBound(mode, ev) || mode == modePanel && digitBound(modeTranscript, ev) {
		return false
	}
	t.count = min(t.count*10+int(ev.b-'0'), mostRepeats)
	return true
}

func digitBound(mode keyMode, ev keyEvent) bool {
	bd := pagerIndex.lookup(mode, ev)
	if bd == nil {
		bd = inputIndex.lookup(mode, ev)
	}
	return bd != nil && bd.action != "line-start"
}

func (t *transcript) takeCount() {
	t.dropped = t.again
	t.dropRepeat()
	t.keyCount, t.count = t.count, 0
}

func (t *transcript) actionCount() int { return t.keyCount }

func (t *transcript) countText() string {
	if t.count == 0 {
		return ""
	}
	return strconv.Itoa(t.count)
}

func repeats(action string) bool {
	d := defaultDocs.actions[action]
	return d != nil && d.repeat
}

func counted(action string, step pagerFunc) pagerFunc {
	if step == nil || !repeats(action) {
		return step
	}
	return func(t *transcript) { t.repeat(func() { step(t) }) }
}

func (t *transcript) repeat(step func()) {
	n := t.keyCount
	t.jumpNote, t.again, t.dropped = "", nil, nil
	step()
	if n > 1 && t.jumpNote == "" {
		t.again = &repeatedStep{step: step, left: n - 1}
		t.stepAgain()
		t.oweScroll()
	}
}

func (t *transcript) stepAgain() {
	r := t.again
	for r != nil && r == t.again && r.left > 0 && t.jump == nil && t.search == nil {
		r.left--
		if r.step(); r.left == 0 || t.jumpNote != "" {
			t.again = nil
		}
	}
}

func (t *transcript) dropRepeat() { t.again, t.owed = nil, 0 }

func (t *transcript) oweScroll() {
	if t.offset < 0 && !t.follow && !t.atAriaFloor() {
		t.owed, t.offset = -t.offset, 0
	}
}

func (t *transcript) payOwedScroll() {
	if t.owed == 0 {
		return
	}
	t.offset -= t.owed
	t.owed = 0
	t.oweScroll()
}
