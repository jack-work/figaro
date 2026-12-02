package cli

import (
	"fmt"
)

type keyMode uint8

const (
	modeIncipit    keyMode = iota // inline streaming; the pager is not up
	modeTranscript                // the pager, no panel, not searching
	modeSearch                    // typing into the '/' box: almost all keys are text
	modeBox                       // typing into the ':' box: the same, for a coordinate
	modePanel                     // a '?'/'!'/'Q' panel is showing
	modeVisual                    // v/V: a visual selection is up and owns the motions
	modeConfirm                   // a y/n question owns the keyboard until it is answered
	modeComposer                  // the composer's NORMAL mode: motions over the draft
	modeList
	numKeyModes
)

type keyModeSet uint16

const (
	inIncipit    keyModeSet = 1 << modeIncipit
	inTranscript keyModeSet = 1 << modeTranscript
	inSearchBox  keyModeSet = 1 << modeSearch
	inBox        keyModeSet = 1 << modeBox
	inPanel      keyModeSet = 1 << modePanel
	inVisual     keyModeSet = 1 << modeVisual
	inConfirm    keyModeSet = 1 << modeConfirm
	inComposer   keyModeSet = 1 << modeComposer
	inList       keyModeSet = 1 << modeList

	// A transcript-mode row is also reachable with a panel up: the panel
	// swallows only its own keys.
	inPager  = inTranscript | inSearchBox | inBox | inPanel | inVisual | inConfirm | inComposer | inList
	inAnyBox = inIncipit | inPager
)

type chordKind uint8

const (
	chordByte       chordKind = iota // a plain byte (raw, or a CSI-u key that reduces to one)
	chordNav                         // the arrow cluster: Up/Down/PgUp/PgDn/Home/End/Left/Right
	chordCtrlLetter                  // a CSI-u Ctrl+<letter> report, modifiers intact
	chordMeta                        // Alt/Meta + a byte: ESC-prefixed, or CSI-u with the Alt bit
)

type chord struct {
	kind chordKind
	b    byte   // chordByte: the byte. chordCtrlLetter: the lowercase letter. chordMeta: the byte Alt was held for.
	nav  navKey // chordNav
}

func byteChord(b byte) chord      { return chord{kind: chordByte, b: b} }
func navChord(n navKey) chord     { return chord{kind: chordNav, nav: n} }
func ctrlChord(letter byte) chord { return chord{kind: chordCtrlLetter, b: letter} }

func metaChord(b byte) chord { return chord{kind: chordMeta, b: b} }

// openPolicy has no usable zero value: every row must say whether it opens the pager.
type openPolicy uint8

const (
	openUnset   openPolicy = iota
	opensPager             // pressing it in incipit yanks the pager up first
	staysInline            // it does not open the pager; `why` says so
)

type keyVerdict uint8

const (
	keyHandled keyVerdict = iota // consumed; go on to the next key
	keyStop                      // the input loop is finished (interrupt/detach)
)

type keyEvent struct {
	b    byte   // chordByte value (0 for the other kinds)
	nav  navKey // chordNav value
	ctrl byte   // chordCtrlLetter value (lowercase letter)
	meta byte   // chordMeta value: the byte Alt was held for

	shift bool
	alt   bool

	mode keyMode
}

func (ev keyEvent) chord() chord {
	switch {
	case ev.nav != navNone:
		return navChord(ev.nav)
	case ev.ctrl != 0:
		return ctrlChord(ev.ctrl)
	case ev.meta != 0:
		return metaChord(ev.meta)
	default:
		return byteChord(ev.b)
	}
}

type keyBinding struct {
	chord chord
	modes keyModeSet

	open openPolicy

	action string
	layer  string
	prefix string

	// Exactly one of pager/input is set. pager rows run inside the transcript
	// under the render lock; input rows run on the read loop and may stop it.
	pager pagerFunc
	input inputFunc
}

var defaultLayers, defaultDocs = shippedKeymap()

var keymap = mustCompile(defaultLayers)

func helpModeQualifier(modes keyModeSet) string {
	switch modes {
	case inBox:
		return "(in :) "
	case inVisual:
		return "(in v) "
	case inPanel, inPit, inList:
		return "(in a list) "
	case inSearchBox:
		return "(in /) "
	case inConfirm:
		return "(asked) "
	case inComposer:
		return "(in ✎) "
	}
	return ""
}

const noBinding = int16(-1)

type pagerFunc = func(*transcript)
type inputFunc = func(*interactiveInput, keyEvent) keyVerdict

type pagerActions struct {
	byByte [int(numKeyModes) * 256]pagerFunc
	byNav  [numKeyModes][navCount]pagerFunc
	byCtrl [numKeyModes][26]pagerFunc
	byMeta [numKeyModes][128]pagerFunc
}

type inputActions struct {
	byByte [int(numKeyModes) * 256]inputFunc
	byNav  [numKeyModes][navCount]inputFunc
	byCtrl [numKeyModes][26]inputFunc
	byMeta [numKeyModes][128]inputFunc
}

type keyIndex struct {
	byByte [numKeyModes][256]int16
	byNav  [numKeyModes][navCount]int16
	byCtrl [numKeyModes][26]int16
	byMeta [numKeyModes][128]int16
}

var (
	pagerAct pagerActions
	inputAct inputActions

	inputIndex keyIndex
	pagerIndex keyIndex

	openerByte [256]bool
	openerNav  [navCount]bool
	openerCtrl [26]bool
	openerMeta [128]bool

	ctrlChordLetters [26]bool

	metaBound [numKeyModes][128]bool
)

const navCount = int(navRight) + 1

var liveRows []keyBinding

func init() {
	liveRows = keymap
	buildKeyIndex()
}

func buildKeyIndex() {
	if len(liveRows) > 32767 {
		panic("keymap: more rows than an int16 index can name")
	}
	pagerAct, inputAct = pagerActions{}, inputActions{}
	openerByte, openerNav, openerCtrl, openerMeta = [256]bool{}, [navCount]bool{}, [26]bool{}, [128]bool{}
	ctrlChordLetters = [26]bool{}
	metaBound = [numKeyModes][128]bool{}
	for m := range numKeyModes {
		for b := range inputIndex.byByte[m] {
			inputIndex.byByte[m][b], pagerIndex.byByte[m][b] = noBinding, noBinding
		}
		for n := range inputIndex.byNav[m] {
			inputIndex.byNav[m][n], pagerIndex.byNav[m][n] = noBinding, noBinding
		}
		for c := range inputIndex.byCtrl[m] {
			inputIndex.byCtrl[m][c], pagerIndex.byCtrl[m][c] = noBinding, noBinding
		}
		for c := range inputIndex.byMeta[m] {
			inputIndex.byMeta[m][c], pagerIndex.byMeta[m][c] = noBinding, noBinding
		}
	}
	prefixRows = map[prefixSlot]*keyBinding{}
	userUnbound = userUnbinds(liveLayers)
	for i := range liveRows {
		bd := &liveRows[i]
		if bd.prefix != "" {
			for m := keyMode(0); m < numKeyModes; m++ {
				if bd.modes&(1<<m) != 0 {
					prefixRows[prefixSlot{bd.prefix, m, bd.chord}] = bd
				}
			}
			continue
		}
		idx := &pagerIndex
		if bd.input != nil {
			idx = &inputIndex
		}
		for m := keyMode(0); m < numKeyModes; m++ {
			if bd.modes&(1<<m) == 0 {
				continue
			}
			switch bd.chord.kind {
			case chordByte:
				idx.byByte[m][bd.chord.b] = int16(i)
				pagerAct.byByte[byteSlot(m, bd.chord.b)] = bd.pager
				inputAct.byByte[byteSlot(m, bd.chord.b)] = bd.input
			case chordNav:
				idx.byNav[m][bd.chord.nav] = int16(i)
				pagerAct.byNav[m][bd.chord.nav] = bd.pager
				inputAct.byNav[m][bd.chord.nav] = bd.input
			case chordCtrlLetter:
				idx.byCtrl[m][bd.chord.b-'a'] = int16(i)
				pagerAct.byCtrl[m][bd.chord.b-'a'] = bd.pager
				inputAct.byCtrl[m][bd.chord.b-'a'] = bd.input
			case chordMeta:
				idx.byMeta[m][bd.chord.b] = int16(i)
				pagerAct.byMeta[m][bd.chord.b] = bd.pager
				inputAct.byMeta[m][bd.chord.b] = bd.input
			}
		}
		if bd.chord.kind == chordCtrlLetter {
			ctrlChordLetters[bd.chord.b-'a'] = true
		}
		if bd.chord.kind == chordMeta && bd.chord.b < 128 {
			for m := keyMode(0); m < numKeyModes; m++ {
				if bd.modes&(1<<m) != 0 {
					metaBound[m][bd.chord.b] = true
				}
			}
		}
		if bd.open == opensPager {
			switch bd.chord.kind {
			case chordByte:
				openerByte[bd.chord.b] = true
			case chordNav:
				openerNav[bd.chord.nav] = true
			case chordCtrlLetter:
				openerCtrl[bd.chord.b-'a'] = true
			case chordMeta:
				openerMeta[bd.chord.b] = true
			}
		}
	}
}

type prefixSlot struct {
	prefix string
	mode   keyMode
	chord  chord
}

var prefixRows map[prefixSlot]*keyBinding

func prefixBinding(prefix string, mode keyMode, ev keyEvent) *keyBinding {
	if prefix == "" {
		return nil
	}
	return prefixRows[prefixSlot{prefix, mode, ev.chord()}]
}

func (a *pagerActions) pager(mode keyMode, ev keyEvent) pagerFunc {
	if ev.nav != navNone {
		if int(ev.nav) >= navCount {
			return nil
		}
		return a.byNav[mode][ev.nav]
	}
	if ev.ctrl != 0 {
		if ev.ctrl < 'a' || ev.ctrl > 'z' {
			return nil
		}
		return a.byCtrl[mode][ev.ctrl-'a']
	}
	if ev.meta != 0 {
		if ev.meta >= 128 {
			return nil
		}
		return a.byMeta[mode][ev.meta]
	}
	return a.byByte[byteSlot(mode, ev.b)]
}

func (a *inputActions) input(mode keyMode, ev keyEvent) inputFunc {
	if ev.nav != navNone {
		if int(ev.nav) >= navCount {
			return nil
		}
		return a.byNav[mode][ev.nav]
	}
	if ev.ctrl != 0 {
		if ev.ctrl < 'a' || ev.ctrl > 'z' {
			return nil
		}
		return a.byCtrl[mode][ev.ctrl-'a']
	}
	if ev.meta != 0 {
		if ev.meta >= 128 {
			return nil
		}
		return a.byMeta[mode][ev.meta]
	}
	return a.byByte[byteSlot(mode, ev.b)]
}

func byteSlot(mode keyMode, b byte) int { return int(mode)<<8 | int(b) }

func (idx *keyIndex) lookup(mode keyMode, ev keyEvent) *keyBinding {
	var i int16
	switch {
	case ev.nav != navNone:
		if int(ev.nav) >= navCount {
			return nil
		}
		i = idx.byNav[mode][ev.nav]
	case ev.ctrl != 0:
		if ev.ctrl < 'a' || ev.ctrl > 'z' {
			return nil
		}
		i = idx.byCtrl[mode][ev.ctrl-'a']
	case ev.meta != 0:
		if ev.meta >= 128 {
			return nil
		}
		i = idx.byMeta[mode][ev.meta]
	default:
		i = idx.byByte[mode][ev.b]
	}
	if i == noBinding {
		return nil
	}
	return &liveRows[i]
}

// ctrlChordLetter reports whether a CSI-u Ctrl report is a chord some row binds,
// rather than one to reduce to its control byte.
func ctrlChordLetter(key modifiedKey) (byte, bool) {
	if !key.ctrl || key.nav != navNone {
		return 0, false
	}
	letter := key.code | 0x20
	if letter < 'a' || letter > 'z' {
		return 0, false
	}
	return letter, ctrlChordLetters[letter-'a']
}

// Per mode: a chord bound only in the ':' box must still reduce to its control
// byte elsewhere.
func ctrlChordBoundIn(mode keyMode, letter byte) bool {
	if letter < 'a' || letter > 'z' {
		return false
	}
	return inputIndex.byCtrl[mode][letter-'a'] != noBinding ||
		pagerIndex.byCtrl[mode][letter-'a'] != noBinding
}

// Alt-b arrives as ESC 'b', indistinguishable from Esc then b in one read. The
// ':' box reads ESC as a prefix wholesale (an unbound M-x is swallowed, not
// "close the box, type x"); everywhere else the prefix is claimed per chord.
func metaBoundIn(mode keyMode, b byte) bool {
	return mode == modeBox || (b < 128 && metaBound[mode][b])
}

// Alt+Shift+B folds to Alt+b; non-letters pass through so M-< and M-> stay addressable.
func metaFold(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b | 0x20
	}
	return b
}

// opensTranscript reports whether a key pressed during incipit yanks the pager up
// first.
func opensTranscript(ev keyEvent) bool {
	switch {
	case ev.nav != navNone:
		return int(ev.nav) < navCount && openerNav[ev.nav]
	case ev.ctrl != 0:
		return ev.ctrl >= 'a' && ev.ctrl <= 'z' && openerCtrl[ev.ctrl-'a']
	case ev.meta != 0:
		return ev.meta < 128 && openerMeta[ev.meta]
	default:
		return openerByte[ev.b]
	}
}

func metaOpens(b byte) bool { return b < 128 && openerMeta[b] }

func opensTranscriptFor(b byte) bool { return openerByte[b] }

func (c chord) String() string {
	switch c.kind {
	case chordNav:
		return "nav:" + navName(c.nav)
	case chordCtrlLetter:
		return fmt.Sprintf("csi-u ctrl-%c", c.b)
	case chordMeta:
		if c.b == 0x7f {
			return "M-DEL"
		}
		return fmt.Sprintf("M-%c", c.b)
	default:
		if c.b < 0x20 || c.b == 0x7f {
			return fmt.Sprintf("0x%02x", c.b)
		}
		return fmt.Sprintf("%q", string(c.b))
	}
}

func navName(n navKey) string {
	switch n {
	case navUp:
		return "Up"
	case navDown:
		return "Down"
	case navPageUp:
		return "PgUp"
	case navPageDown:
		return "PgDn"
	case navHome:
		return "Home"
	case navEnd:
		return "End"
	case navLeft:
		return "Left"
	case navRight:
		return "Right"
	}
	return "none"
}

var userUnbound map[prefixSlot]bool

func userUnbinds(layers []keyLayer) map[prefixSlot]bool {
	out := map[prefixSlot]bool{}
	for _, l := range layers {
		if l.prefix {
			continue
		}
		for _, b := range l.binds {
			if b.action != "" {
				continue
			}
			spec, err := parseKeySpec(b.keys)
			if err != nil {
				continue
			}
			for _, c := range spec.chords {
				for m := keyMode(0); m < numKeyModes; m++ {
					if l.modes&(1<<m) != 0 {
						out[prefixSlot{"", m, c}] = true
					}
				}
			}
		}
	}
	return out
}
