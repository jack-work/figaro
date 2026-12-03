package form

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

const PathGrantsKey = GrantsKey + ".paths"

type PathGrant struct {
	Path  string    `json:"path"`
	Mode  string    `json:"mode"`
	Until time.Time `json:"until"`
	Node  string    `json:"node,omitempty"`
}

func (g PathGrant) Write() bool { return g.Mode == "rw" }

func (g PathGrant) check() error {
	if g.Path == "" || !filepath.IsAbs(g.Path) || filepath.Clean(g.Path) != g.Path {
		return fmt.Errorf("%q is not a clean absolute path", g.Path)
	}
	if g.Mode != "ro" && g.Mode != "rw" {
		return fmt.Errorf("%s: mode is ro or rw, not %q", g.Path, g.Mode)
	}
	if g.Until.IsZero() {
		return fmt.Errorf("%s: a grant needs an until", g.Path)
	}
	return nil
}

func ShapePathGrants() Shape {
	return Shape{Name: `list of {path, mode: "ro"|"rw", until: RFC 3339, node?}`, check: func(raw json.RawMessage) error {
		_, err := decodePathGrants(raw)
		return err
	}}
}

func decodePathGrants(raw json.RawMessage) ([]PathGrant, error) {
	var l []PathGrant
	if json.Unmarshal(raw, &l) != nil || l == nil {
		return nil, want(`a list of {path, mode, until, node?}`, raw)
	}
	for _, g := range l {
		if err := g.check(); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func PathGrants(s Snapshot) ([]PathGrant, error) {
	raw, ok := s.Get(PathGrantsKey)
	if !ok {
		return nil, nil
	}
	l, err := decodePathGrants(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", PathGrantsKey, err)
	}
	return l, nil
}

func LivePathGrants(gs []PathGrant, node string, now time.Time) []PathGrant {
	return slices.DeleteFunc(slices.Clone(gs), func(g PathGrant) bool {
		return !now.Before(g.Until) || (g.Node != "" && g.Node != node)
	})
}
