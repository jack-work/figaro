package cli

import (
	"fmt"
	"strings"
	"testing"
)

// The canonical encoding; key_nav_test.go covers the others.
func navSequence(n navKey) string {
	switch n {
	case navUp:
		return "\x1b[A"
	case navDown:
		return "\x1b[B"
	case navPageUp:
		return "\x1b[5~"
	case navPageDown:
		return "\x1b[6~"
	case navHome:
		return "\x1b[H"
	case navEnd:
		return "\x1b[F"
	case navLeft:
		return "\x1b[D"
	case navRight:
		return "\x1b[C"
	}
	return ""
}

func metaSequence(b byte) string { return "\x1b" + string(b) }

func ctrlSequence(letter byte, shift bool) string {
	mods := 1 + 4 // ctrl
	if shift {
		mods += 1
	}
	return fmt.Sprintf("\x1b[%d;%du", letter, mods)
}

func bindingInput(b *keyBinding) string {
	switch b.chord.kind {
	case chordNav:
		return navSequence(b.chord.nav)
	case chordCtrlLetter:
		return ctrlSequence(b.chord.b, false)
	case chordMeta:
		return metaSequence(b.chord.b)
	default:
		return string(b.chord.b)
	}
}

func TestKeymap_NoDuplicateBindingPerMode(t *testing.T) {
	type slot struct {
		c    chord
		m    keyMode
		leve string
	}
	seen := map[slot]int{}
	for i := range keymap {
		bd := &keymap[i]
		if bd.prefix != "" {
			continue
		}
		level := "pager"
		if bd.input != nil {
			level = "input"
		}
		for m := keyMode(0); m < numKeyModes; m++ {
			if bd.modes&(1<<m) == 0 {
				continue
			}
			s := slot{bd.chord, m, level}
			if prev, dup := seen[s]; dup {
				t.Fatalf("%s bound twice at the %s level in %s mode (rows %d and %d)",
					bd.chord, level, modeName(m), prev, i)
			}
			seen[s] = i
		}
	}
}

func TestKeymap_EveryRowIsWellFormed(t *testing.T) {
	for i := range keymap {
		bd := &keymap[i]
		if bd.prefix != "" {
			continue
		}
		switch {
		case bd.pager == nil && bd.input == nil:
			t.Errorf("%s: no action", bd.chord)
		case bd.pager != nil && bd.input != nil:
			t.Errorf("%s: both a pager and an input action", bd.chord)
		}
		if bd.modes == 0 {
			t.Errorf("%s: live in no mode at all", bd.chord)
		}
		if bd.open == openUnset {
			t.Errorf("%s: no open policy: say whether it opens the pager from incipit", bd.chord)
		}
		if bd.chord.kind == chordCtrlLetter && (bd.chord.b < 'a' || bd.chord.b > 'z') {
			t.Errorf("%s: a ctrl chord must name a lowercase letter", bd.chord)
		}
		if bd.chord.kind == chordNav && (bd.chord.nav == navNone || int(bd.chord.nav) >= navCount) {
			t.Errorf("%s: not a navigation key", bd.chord)
		}
		// A Meta chord is a low, non-control byte, except Alt+Enter: ESC
		// CR, or CSI-u 13;3u.
		if bd.chord.kind == chordMeta && (bd.chord.b >= 128 || (bd.chord.b < 0x20 && bd.chord.b != 0x7f && bd.chord.b != 0x0d)) {
			t.Errorf("%s: not a key Meta can be held for", bd.chord)
		}
		// A pager row can never be live in incipit: the pager is not up.
		if bd.pager != nil && bd.modes&inIncipit != 0 {
			t.Errorf("%s: a pager action cannot run in incipit", bd.chord)
		}
	}
}

func TestKeymap_OpenersReallyOpenThePager(t *testing.T) {
	for i := range keymap {
		bd := &keymap[i]
		if bd.prefix != "" {
			continue
		}
		if bd.open != opensPager {
			continue
		}
		in, lt := navInput(t, &countingWriter{}, false)
		if rest := feed(t, in, bindingInput(bd)); len(rest) != 0 {
			t.Fatalf("%s: consume held %q", bd.chord, rest)
		}
		if !lt.transcriptActive() {
			t.Errorf("%s is marked as an opener but did not open the pager", bd.chord)
		}
	}
}

// ^L and ^T enter through their own action, so they are not openers in the gate sense.
func TestKeymap_InlineKeysStayInline(t *testing.T) {
	entersByAction := map[byte]bool{0x0c: true, 0x14: true} // ^L, ^T
	stopsTheLoop := map[byte]bool{0x03: true, 0x04: true, 'q': true}
	for i := range keymap {
		bd := &keymap[i]
		if bd.prefix != "" {
			continue
		}
		if bd.open != staysInline || bd.chord.kind != chordByte {
			continue
		}
		if entersByAction[bd.chord.b] || stopsTheLoop[bd.chord.b] {
			continue
		}
		if bd.modes&inIncipit == 0 {
			continue // not even live there
		}
		in, lt := navInput(t, &countingWriter{}, false)
		in.tc = newRecordingTerminal() // 'y' copies the aria id in incipit
		if rest := feed(t, in, bindingInput(bd)); len(rest) != 0 {
			t.Fatalf("%s: consume held %q", bd.chord, rest)
		}
		if lt.transcriptActive() {
			t.Errorf("%s (%s) says it stays inline but opened the pager", bd.chord, bd.action)
		}
	}
}

func TestHelp_PanelListsWhatTheModeCanPress(t *testing.T) {
	body := strings.Join(helpBody(modeTranscript, false), "\n")
	for _, want := range []string{"  Leaving", "  Moving", "j/Down · k/Up", "one line down / one line up"} {
		if !strings.Contains(body, want) {
			t.Errorf("transcript help lacks %q:\n%s", want, body)
		}
	}
	for _, absent := range []string{"kill to the end of the line", "insert after the cursor", "answer yes"} {
		if strings.Contains(body, absent) {
			t.Errorf("transcript help lists %q, which the transcript cannot press", absent)
		}
	}
}

func TestHelp_AKeyShowsEveryMode(t *testing.T) {
	body := strings.Join(helpBody(modeTranscript, true), "\n")
	for _, want := range []string{"kill to the end of the line", "insert after the cursor", "answer yes"} {
		if !strings.Contains(body, want) {
			t.Errorf("the all-keys help lacks %q", want)
		}
	}
}

func TestHelp_AModeUsesItsOwnWordsForAnAction(t *testing.T) {
	list := strings.Join(helpBody(modeList, false), "\n")
	if !strings.Contains(list, "select the next row / select the previous row") {
		t.Errorf("list help does not use the list wording for down/up:\n%s", list)
	}
}

func TestHelp_AStarInThePanelTogglesEveryKey(t *testing.T) {
	tr := &transcript{w: 200, h: 100}
	tr.helpFrom = modeTranscript
	tr.openHelpPit()
	before := len(tr.helpPitRows())
	pagerHelpAll(tr)
	if !tr.helpAll || len(tr.helpPitRows()) <= before {
		t.Fatalf("the star did not widen the help (rows %d -> %d)", before, len(tr.helpPitRows()))
	}
}
