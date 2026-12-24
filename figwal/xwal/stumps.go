package xwal

import (
	"fmt"
	"sort"
	"strings"
)

func (t *Trunks) CreateStump(name string) error {
	endMutation, err := t.beginFlatCreate()
	if err != nil {
		return err
	}
	defer endMutation()
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("xwal: invalid stump name %q", name)
	}
	if err := t.Known(name); err != nil {
		return err
	}
	if n := t.node(name); n != nil {
		return fmt.Errorf("xwal: stump %q already exists", name)
	}
	if err := t.forkFlatNamed("", name, "loadout"); err != nil {
		return fmt.Errorf("xwal: create-stump %q: %w", name, err)
	}
	return nil
}

func (t *Trunks) RemoveStump(name string) error {
	if err := t.EveryMarkerRead(); err != nil {
		return err
	}
	if err := t.lockCurrent(); err != nil {
		return err
	}
	err := t.removeStumpLocked(name)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	t.drainRemovals()
	return nil
}

func (t *Trunks) removeStumpLocked(name string) error {
	n := t.node(name)
	if n == nil || n.Kind != "loadout" {
		return fmt.Errorf("%w %q", ErrUnknownStump, name)
	}
	if kids := t.idx.ChildrenOf(name); len(kids) > 0 {
		return fmt.Errorf("%w: %q has %d", ErrStumpHasChildren, name, len(kids))
	}
	return t.commitRemoval(t.componentOfLocked([]string{name}), removalToken())
}

func (t *Trunks) StumpHead(name string) (*XWAL, error) {
	return t.viewNode("stump:"+name, func() (string, error) {
		if n := t.node(name); n == nil || n.Kind != "loadout" {
			return "", fmt.Errorf("xwal: no stump %q", name)
		}
		return name, nil
	})
}

func (t *Trunks) SpawnUnderStump(name string) (TrunkID, error) {
	return t.SpawnUnderStumpKind(name, "conversation")
}

func (t *Trunks) SpawnUnderStumpKind(name, kind string, opts ...SpawnOption) (TrunkID, error) {
	if err := t.ensureCurrentTopology(); err != nil {
		return "", err
	}
	if n := t.node(name); n == nil || n.Kind != "loadout" {
		return "", fmt.Errorf("xwal: no stump %q", name)
	}
	return t.bear(birthPlan{parent: name, kind: kind, mintTrunk: true, sc: spawnConfigOf(opts)})
}

func (t *Trunks) IsStump(name string) bool {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return false
	}
	defer endRead()
	n := t.node(name)
	return n != nil && n.Kind == "loadout"
}

type StumpInfo struct {
	Name     string
	Children []TrunkID
}

func (t *Trunks) Stumps() []StumpInfo {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return nil
	}
	defer endRead()
	var out []StumpInfo
	kids := t.idx.ChildIndex()
	for key, n := range t.idx.All() {
		if n.Kind != "loadout" {
			continue
		}
		si := StumpInfo{Name: key}
		for _, ck := range kids[key] {
			if c := t.node(ck); c != nil && c.Trunk != "" {
				si.Children = append(si.Children, c.Trunk)
			}
		}
		sort.Strings(si.Children)
		out = append(out, si)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
