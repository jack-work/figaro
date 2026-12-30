package cli

import (
	"fmt"
	"io/fs"

	"github.com/BurntSushi/toml"

	figaro "github.com/jack-work/figaro"
)

const keymapFile = "skills/figaro/reference/keymap.toml"

type keymapDoc struct {
	Schema   int                        `toml:"schema"`
	Modes    map[string]string          `toml:"modes"`
	ModeSets map[string][]string        `toml:"mode-sets"`
	Sections []keymapSectionDoc         `toml:"section"`
	Actions  map[string]keymapActionDoc `toml:"action"`
	Layers   []keymapLayerDoc           `toml:"layer"`
}

type keymapSectionDoc struct {
	Title   string   `toml:"title"`
	Hidden  bool     `toml:"hidden"`
	Actions []string `toml:"actions"`
}

type keymapActionDoc struct {
	Summary string            `toml:"summary"`
	With    []string          `toml:"with"`
	Row     string            `toml:"row"`
	In      map[string]string `toml:"in"`
	Count   bool              `toml:"count"`
	Repeat  bool              `toml:"repeat"`
}

type keymapLayerDoc struct {
	Name   string          `toml:"name"`
	Prefix bool            `toml:"prefix"`
	Modes  []string        `toml:"modes"`
	Bind   []keymapBindDoc `toml:"bind"`
}

type keymapBindDoc struct {
	Keys string `toml:"keys"`
	Do   string `toml:"do"`
}

var modeByName = map[string]keyModeSet{
	"incipit":    inIncipit,
	"transcript": inTranscript,
	"search":     inSearchBox,
	"command":    inBox,
	"panel":      inPanel,
	"visual":     inVisual,
	"confirm":    inConfirm,
	"composer":   inComposer,
	"list":       inList,
}

type actionDoc struct {
	name    string
	summary string
	with    []string
	row     string
	in      map[string]string
	count   bool
	repeat  bool
}

type helpSection struct {
	title   string
	hidden  bool
	actions []string
}

type keymapDocs struct {
	actions  map[string]*actionDoc
	sections []helpSection
}

func shippedKeymap() ([]keyLayer, keymapDocs) {
	data, err := fs.ReadFile(figaro.Skills, keymapFile)
	if err != nil {
		panic("keymap: " + err.Error())
	}
	layers, docs, err := parseKeymapDocs(data)
	if err != nil {
		panic("keymap: " + keymapFile + ": " + err.Error())
	}
	return layers, docs
}

func parseKeymap(data []byte) ([]keyLayer, error) {
	layers, _, err := parseKeymapDocs(data)
	return layers, err
}

func parseKeymapDocs(data []byte) ([]keyLayer, keymapDocs, error) {
	var doc keymapDoc
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, keymapDocs{}, err
	}
	if doc.Schema != 1 {
		return nil, keymapDocs{}, fmt.Errorf("schema %d, want 1", doc.Schema)
	}
	sets := make(map[string]keyModeSet, len(doc.ModeSets))
	var resolve func(name string, seen map[string]bool) (keyModeSet, error)
	resolve = func(name string, seen map[string]bool) (keyModeSet, error) {
		if m, ok := modeByName[name]; ok {
			return m, nil
		}
		if m, ok := sets[name]; ok {
			return m, nil
		}
		members, ok := doc.ModeSets[name]
		if !ok {
			return 0, fmt.Errorf("unknown mode %q", name)
		}
		if seen[name] {
			return 0, fmt.Errorf("mode set %q contains itself", name)
		}
		seen[name] = true
		var set keyModeSet
		for _, member := range members {
			m, err := resolve(member, seen)
			if err != nil {
				return 0, err
			}
			set |= m
		}
		sets[name] = set
		return set, nil
	}
	layers := make([]keyLayer, 0, len(doc.Layers))
	for _, l := range doc.Layers {
		var modes keyModeSet
		for _, name := range l.Modes {
			m, err := resolve(name, map[string]bool{})
			if err != nil {
				return nil, keymapDocs{}, fmt.Errorf("layer %s: %w", l.Name, err)
			}
			modes |= m
		}
		binds := make([]keyBind, 0, len(l.Bind))
		for _, b := range l.Bind {
			binds = append(binds, bind(b.Keys, b.Do))
		}
		layers = append(layers, keyLayer{name: l.Name, modes: modes, prefix: l.Prefix, binds: binds})
	}
	docs, err := buildKeymapDocs(doc)
	if err != nil {
		return nil, keymapDocs{}, err
	}
	return layers, docs, nil
}

func buildKeymapDocs(doc keymapDoc) (keymapDocs, error) {
	docs := keymapDocs{actions: make(map[string]*actionDoc, len(doc.Actions))}
	for _, name := range sortedNames(doc.Actions) {
		d := doc.Actions[name]
		if d.Summary == "" {
			return docs, fmt.Errorf("action %s: no summary", name)
		}
		for mode := range d.In {
			if _, ok := modeByName[mode]; !ok {
				return docs, fmt.Errorf("action %s: in.%s is not a mode", name, mode)
			}
		}
		docs.actions[name] = &actionDoc{name: name, summary: d.Summary, with: d.With, row: d.Row, in: d.In, count: d.Count, repeat: d.Repeat}
	}
	placed := map[string]string{}
	place := func(name, where string) error {
		if docs.actions[name] == nil {
			return fmt.Errorf("%s names %s, which has no [action.%s]", where, name, name)
		}
		if first, dup := placed[name]; dup {
			return fmt.Errorf("%s places %s, already placed by %s", where, name, first)
		}
		placed[name] = where
		return nil
	}
	for _, sec := range doc.Sections {
		if sec.Title == "" {
			return docs, fmt.Errorf("a section has no title")
		}
		var actions []string
		for _, name := range sec.Actions {
			if err := place(name, "section "+sec.Title); err != nil {
				return docs, err
			}
			for _, member := range docs.actions[name].with {
				if err := place(member, "the row of "+name); err != nil {
					return docs, err
				}
			}
			actions = append(actions, name)
		}
		docs.sections = append(docs.sections, helpSection{title: sec.Title, hidden: sec.Hidden, actions: actions})
	}
	for _, name := range sortedNames(docs.actions) {
		if _, ok := placed[name]; !ok {
			return docs, fmt.Errorf("action %s sits in no section", name)
		}
	}
	return docs, nil
}
