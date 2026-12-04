package rpc

import (
	"encoding/json"
	"strings"
)

type FormView struct {
	Rows    []string     `json:"rows"`
	Via     string       `json:"via,omitempty"`
	RowAria string       `json:"row_aria,omitempty"`
	Mount   string       `json:"mount,omitempty"`
	Open    []string     `json:"open,omitempty"`
	Sort    string       `json:"sort,omitempty"`
	Label   string       `json:"label,omitempty"`
	Badge   string       `json:"badge,omitempty"`
	Aside   string       `json:"aside,omitempty"`
	Through string       `json:"through,omitempty"`
	Skip    string       `json:"skip,omitempty"`
	Mark    *ViewMark    `json:"mark,omitempty"`
	Overlay *ViewOverlay `json:"overlay,omitempty"`
	Actions []ViewAction `json:"actions,omitempty"`
}

type ViewOverlay struct {
	Form string `json:"form"`
	Key  string `json:"key"`
}

type ViewMark struct {
	Key          string `json:"key,omitempty"`
	KeySubject   string `json:"key_subject,omitempty"`
	Equals       string `json:"equals,omitempty"`
	GroupSubject string `json:"group_subject,omitempty"`
	RowSubject   string `json:"row_subject,omitempty"`
}

type ViewTarget string

const (
	TargetRow     ViewTarget = ""
	TargetSubject ViewTarget = "subject"
)

type ViewArg string

const (
	ArgGroup ViewArg = "group"
	ArgRow   ViewArg = "row"
)

type ViewLocal string

const ViewAttend ViewLocal = "attend"

type ViewAction struct {
	Action  string             `json:"action"`
	Label   string             `json:"label"`
	Method  string             `json:"method,omitempty"`
	Local   ViewLocal          `json:"local,omitempty"`
	Params  json.RawMessage    `json:"params,omitempty"`
	Confirm bool               `json:"confirm,omitempty"`
	Target  ViewTarget         `json:"target,omitempty"`
	Args    map[string]ViewArg `json:"args,omitempty"`
}

var legacyViewKeys = map[string]string{
	"Enter": "activate",
	"x":     "delete",
	"r":     "restore",
	"X":     "delete-now",
}

var WireLegacyNames = map[string][]string{
	"ViewAction": {"key"},
}

type viewActionBody ViewAction

type viewActionJSON struct {
	viewActionBody
	Key string `json:"key,omitempty"`
}

func legacyViewKeyOf(action string) string {
	for key, name := range legacyViewKeys {
		if name == action {
			return key
		}
	}
	return ""
}

func (a ViewAction) MarshalJSON() ([]byte, error) {
	return json.Marshal(viewActionJSON{viewActionBody(a), legacyViewKeyOf(a.Action)})
}

func (a *ViewAction) UnmarshalJSON(b []byte) error {
	var w viewActionJSON
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.Action == "" && w.Key != "" {
		w.Action = legacyViewKeys[w.Key]
	}
	*a = ViewAction(w.viewActionBody)
	return nil
}

func MatchPath(patterns []string, segs []string) (group string, ok bool) {
	for _, p := range patterns {
		pat := strings.Split(p, ".")
		if g, ok := matchSegs(pat, segs, ""); ok {
			if strings.Count(p, "*") < 2 || pat[len(pat)-1] != "*" || strings.Contains(p, "**") {
				g = ""
			}
			return g, true
		}
	}
	return "", false
}

func matchSegs(pat, segs []string, group string) (string, bool) {
	if len(pat) == 0 {
		return group, len(segs) == 0
	}
	switch pat[0] {
	case "**":
		for n := 1; n <= len(segs); n++ {
			if g, ok := matchSegs(pat[1:], segs[n:], group); ok {
				return g, true
			}
		}
		return "", false
	case "*":
		if len(segs) == 0 {
			return "", false
		}
		if group == "" {
			group = segs[0]
		}
		return matchSegs(pat[1:], segs[1:], group)
	}
	if len(segs) == 0 || segs[0] != pat[0] {
		return "", false
	}
	return matchSegs(pat[1:], segs[1:], group)
}
