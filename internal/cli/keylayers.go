package cli

import (
	"fmt"
	"strings"
)

type keyImpl struct {
	modes keyModeSet
	pager pagerFunc
	input inputFunc
	opens bool
}

type keyAction struct {
	name  string
	impls []keyImpl
}

type keyBind struct {
	keys   string
	action string
}

type keyLayer struct {
	name   string
	modes  keyModeSet
	prefix bool
	binds  []keyBind
}

const (
	prefixAction  = "prefix:"
	commandAction = ":"
	programAction = "!"
)

const commandModes = inIncipit | inTranscript | inPanel | inVisual | inList | inComposer

func boundCommand(action string) (string, bool) {
	if !strings.HasPrefix(action, commandAction) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(action, commandAction)), true
}

func commandBinding(action string) *keyAction {
	line, ok := boundCommand(action)
	if !ok || line == "" {
		return nil
	}
	bound, args := boundActionCommand(line)
	a := named(action, atInput(commandModes, func(in *interactiveInput, _ keyEvent) keyVerdict {
		if bound != nil && in.countTyped() {
			in.runActionCommand(bound, args)
			return keyHandled
		}
		in.mu.Lock()
		defer in.mu.Unlock()
		if in.lt.tr.command == nil {
			in.lt.tr.setCommandNoteAt(line+": this session cannot run commands", alertError)
			return keyHandled
		}
		in.lt.tr.command(line)
		return keyHandled
	}))
	return &a
}

func boundActionCommand(line string) (*keyAction, []string) {
	words := tokenize(line)
	if len(words) == 0 {
		return nil, nil
	}
	a, _ := actionCommand(words[0])
	return a, words[1:]
}

func (in *interactiveInput) countTyped() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.lt.tr.keyCount > 0
}

func boundProgram(action string) (string, bool) {
	if !strings.HasPrefix(action, programAction) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(action, programAction)), true
}

func programBinding(action string) *keyAction {
	spec, ok := boundProgram(action)
	if !ok || len(tokenize(spec)) == 0 {
		return nil
	}
	a := named(action, atPager(inVisual, func(t *transcript) {
		if t.runProgram == nil {
			t.note("this session cannot run a program")
			return
		}
		t.withTextUnderCursor(func(text string) { t.runProgram(spec, text) })
	}))
	return &a
}

func atPager(m keyModeSet, f pagerFunc) keyImpl      { return keyImpl{modes: m, pager: f} }
func atPagerOpens(m keyModeSet, f pagerFunc) keyImpl { return keyImpl{modes: m, pager: f, opens: true} }
func atInput(m keyModeSet, f inputFunc) keyImpl      { return keyImpl{modes: m, input: f} }
func atInputOpens(m keyModeSet, f inputFunc) keyImpl { return keyImpl{modes: m, input: f, opens: true} }

func named(name string, impls ...keyImpl) keyAction { return keyAction{name: name, impls: impls} }

func bind(keys, action string) keyBind {
	return keyBind{keys: keys, action: action}
}

func (a *keyAction) implIn(m keyMode) *keyImpl {
	for i := range a.impls {
		if a.impls[i].modes&(1<<m) != 0 {
			return &a.impls[i]
		}
	}
	return nil
}

func (a *keyAction) modes() keyModeSet {
	var all keyModeSet
	for _, im := range a.impls {
		all |= im.modes
	}
	return all
}

var actionByName = func() map[string]*keyAction {
	m := make(map[string]*keyAction, len(keyActions))
	for i := range keyActions {
		a := &keyActions[i]
		if m[a.name] != nil {
			panic("keymap: two actions named " + a.name)
		}
		m[a.name] = a
	}
	return m
}()

func layerByName(layers []keyLayer, name string) *keyLayer {
	for i := range layers {
		if layers[i].name == name {
			return &layers[i]
		}
	}
	return nil
}

func refuseManyKeys(keys string) string {
	if strings.ContainsAny(keys, " \t") {
		return "one key per binding: bind each key on its own line"
	}
	return ""
}

type compileDiag struct {
	layer string
	keys  string
	text  string
}

func (d compileDiag) String() string {
	return fmt.Sprintf("[%s] %s: %s", d.layer, d.keys, d.text)
}

func prefixArming(layers []keyLayer) map[string]*keyAction {
	out := map[string]*keyAction{}
	for _, l := range layers {
		if !l.prefix {
			continue
		}
		name := l.name
		a := named(prefixAction+name, atPagerOpens(l.modes, func(t *transcript) { t.pending, t.count = name, t.keyCount }))
		out[a.name] = &a
	}
	return out
}

func compileLayers(layers []keyLayer) ([]keyBinding, []compileDiag) {
	var rows []keyBinding
	var diags []compileDiag
	arming := prefixArming(layers)
	claims := map[string]map[chord]keyModeSet{}
	for _, l := range layers {
		scope := ""
		if l.prefix {
			scope = l.name
		}
		if claims[scope] == nil {
			claims[scope] = map[chord]keyModeSet{}
		}
		claimed := claims[scope]
		for _, b := range l.binds {
			if why := refuseManyKeys(b.keys); why != "" {
				diags = append(diags, compileDiag{l.name, b.keys, why})
				continue
			}
			if b.action == "" {
				spec, err := parseKeySpec(b.keys)
				if err != nil {
					diags = append(diags, compileDiag{l.name, b.keys, err.Error()})
					continue
				}
				for _, c := range spec.chords {
					claimed[c] |= l.modes
				}
				continue
			}
			a := actionByName[b.action]
			if a == nil {
				a = arming[b.action]
			}
			if a == nil {
				a = commandBinding(b.action)
			}
			if a == nil {
				a = programBinding(b.action)
			}
			if a == nil {
				diags = append(diags, compileDiag{l.name, b.keys, fmt.Sprintf("no action named %q", b.action)})
				continue
			}
			if l.prefix && strings.HasPrefix(a.name, prefixAction) {
				diags = append(diags, compileDiag{l.name, b.keys, "a prefix cannot arm another prefix"})
				continue
			}
			if a.modes()&l.modes == 0 {
				diags = append(diags, compileDiag{l.name, b.keys, fmt.Sprintf("%s does nothing in any mode this layer applies to", b.action)})
				continue
			}
			spec, err := parseKeySpec(b.keys)
			if err != nil {
				diags = append(diags, compileDiag{l.name, b.keys, err.Error()})
				continue
			}
			for _, c := range spec.chords {
				for _, im := range a.impls {
					m := im.modes & l.modes &^ claimed[c]
					if im.pager != nil {
						m &^= inIncipit
					}
					if m == 0 {
						continue
					}
					claimed[c] |= m
					open := staysInline
					if im.opens {
						open = opensPager
					}
					if l.prefix {
						open = staysInline
					}
					rows = append(rows, keyBinding{
						chord: c, modes: m, open: open,
						pager: im.pager, input: im.input, action: a.name, layer: l.name, prefix: scope,
					})
				}
			}
		}
	}
	return rows, diags
}

func mustCompile(layers []keyLayer) []keyBinding {
	rows, diags := compileLayers(layers)
	if len(diags) > 0 {
		panic("keymap: the default layers do not compile: " + diags[0].String())
	}
	return rows
}
