package cli

import (
	"fmt"
	"io/fs"

	"github.com/BurntSushi/toml"

	figaro "github.com/jack-work/figaro"
)

const keymapFile = "skills/figaro/reference/keymap.toml"

type keymapDoc struct {
	Schema   int                 `toml:"schema"`
	Modes    map[string]string   `toml:"modes"`
	ModeSets map[string][]string `toml:"mode-sets"`
	Layers   []keymapLayerDoc    `toml:"layer"`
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
	Help string `toml:"help"`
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

var helpByName = map[string]helpID{
	"scroll":            helpScroll,
	"arrows":            helpArrows,
	"home-end":          helpHomeEnd,
	"search":            helpSearch,
	"search-hits":       helpSearchHits,
	"search-flat":       helpSearchFlat,
	"search-repeat":     helpSearchRepeat,
	"jump":              helpJump,
	"draft":             helpDraft,
	"composer-send":     helpComposerSend,
	"composer-normal":   helpComposerNormal,
	"composer-motions":  helpComposerMotions,
	"composer-mark":     helpComposerMark,
	"yank":              helpYank,
	"more":              helpMore,
	"sticky":            helpSticky,
	"question-travel":   helpQuestionTravel,
	"select":            helpSelect,
	"select-extend":     helpSelectExtend,
	"expand":            helpExpand,
	"tool-body":         helpToolBody,
	"interrupt":         helpInterrupt,
	"hang-up":           helpHangUp,
	"hang-up-drop":      helpHangUpDrop,
	"escape":            helpEscape,
	"listen":            helpListen,
	"detach":            helpDetach,
	"status-panel":      helpStatusPanel,
	"queued-panel":      helpQueuedPanel,
	"decision-pit":      helpDecisionPit,
	"notifications":     helpNotifications,
	"help-panel":        helpHelpPanel,
	"list-pit":          helpListPit,
	"confirm":           helpConfirm,
	"pit-enter":         helpPitEnter,
	"pit-tree":          helpPitTree,
	"pit-fold":          helpPitFold,
	"pit-sort":          helpPitSort,
	"visual-select":     helpVisualSelect,
	"visual-attend":     helpVisualAttend,
	"open-editor":       helpOpenEditor,
	"visual-open-path":  helpVisualOpenPath,
	"cmd-history":       helpCmdHistory,
	"cmd-complete":      helpCmdComplete,
	"cmd-edit":          helpCmdEdit,
	"cmd-paste":         helpCmdPaste,
	"cmd-abort":         helpCmdAbort,
	"pit-drop":          helpPitDrop,
	"leave-pit":         helpLeavePit,
	"form-pit":          helpFormPit,
	"list-scroll":       helpListScroll,
	"send-to":           helpSendTo,
	"list-state":        helpListState,
	"focus":             helpFocus,
	"pinned":            helpPinned,
	"visual":            helpVisual,
	"visual-cols":       helpVisualCols,
	"visual-yank-coord": helpVisualYankCoord,
	"visual-motions":    helpVisualMotions,
	"cmd-submit-snap":   helpCmdSubmitSnap,
	"fork-jump":         helpForkJump,
	"comment-jump":      helpCommentJump,
	"comment-delete":    helpCommentDelete,
	"attend":            helpAttend,
	"aria-jump":         helpAriaJump,
	"recent-pit":        helpRecentPit,
	"studies-pit":       helpStudiesPit,
	"study-tab":         helpStudyTab}

func shippedKeymap() []keyLayer {
	data, err := fs.ReadFile(figaro.Skills, keymapFile)
	if err != nil {
		panic("keymap: " + err.Error())
	}
	layers, err := parseKeymap(data)
	if err != nil {
		panic("keymap: " + keymapFile + ": " + err.Error())
	}
	return layers
}

func parseKeymap(data []byte) ([]keyLayer, error) {
	var doc keymapDoc
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != 1 {
		return nil, fmt.Errorf("schema %d, want 1", doc.Schema)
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
				return nil, fmt.Errorf("layer %s: %w", l.Name, err)
			}
			modes |= m
		}
		binds := make([]keyBind, 0, len(l.Bind))
		for _, b := range l.Bind {
			help := helpNone
			if b.Help != "" {
				h, ok := helpByName[b.Help]
				if !ok {
					return nil, fmt.Errorf("layer %s: %s: unknown help row %q", l.Name, b.Keys, b.Help)
				}
				help = h
			}
			binds = append(binds, bind(b.Keys, b.Do, help))
		}
		layers = append(layers, keyLayer{name: l.Name, modes: modes, prefix: l.Prefix, binds: binds})
	}
	return layers, nil
}
