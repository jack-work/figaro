package xwal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var ErrRemovalRaced = errors.New("xwal: the removal set kept changing")

func (t *Trunks) Remove(trunk string, recursive bool) error {
	_, err := t.remove(trunk, recursive, nil)
	return err
}

var ErrRemovesMore = errors.New("xwal: a removal would take more than was decided")

func (t *Trunks) lockCurrent() error {
	t.mu.Lock()
	if epoch := rootTopologyEpoch(t.registryRoot); t.rootEpoch.Load() != epoch {
		if err := t.rebuild(); err != nil {
			t.mu.Unlock()
			return err
		}
		t.rootEpoch.Store(epoch)
	}
	return nil
}

func (t *Trunks) remove(trunk string, recursive bool, decided []TrunkID) ([]TrunkID, error) {
	for tries := 1; ; tries++ {
		c, removed, token, err := t.planRemoval(trunk, recursive, decided)
		if err != nil {
			return nil, err
		}
		if err := t.lockCurrent(); err != nil {
			return nil, errors.Join(err, t.abandonRemoval(c, token))
		}
		now, _, err := t.removalSet(trunk, recursive)
		if err != nil || !sameComponent(now, c) {
			t.mu.Unlock()
			if aerr := t.abandonRemoval(c, token); aerr != nil {
				return nil, aerr
			}
			if err != nil {
				return nil, err
			}
			if tries == 3 {
				return nil, fmt.Errorf("%w: %q changed under its removal %d times", ErrRemovalRaced, trunk, tries)
			}
			continue
		}
		err = t.unlinkPlanned(c, token)
		t.mu.Unlock()
		if err != nil {
			return nil, err
		}
		t.drainRemovals()
		return removed, nil
	}
}

func (t *Trunks) planRemoval(trunk string, recursive bool, decided []TrunkID) (Component, []TrunkID, string, error) {
	c, removed, err := t.readRemovalSet(trunk, recursive)
	if err == nil {
		err = t.EveryMarkerRead(componentKeys(c)...)
	}
	if err != nil {
		return Component{}, nil, "", err
	}
	for tries := 1; ; tries++ {
		keys := componentKeys(c)
		t.markDead(keys)
		t.awaitPublishesInFlight()
		now, nowRemoved, err := t.readRemovalSet(trunk, recursive)
		if err != nil {
			t.unmarkDead(keys)
			return Component{}, nil, "", err
		}
		if sameComponent(now, c) {
			break
		}
		t.unmarkDead(keys)
		if tries == 3 {
			return Component{}, nil, "", fmt.Errorf("%w: %q grew under its removal %d times", ErrRemovalRaced, trunk, tries)
		}
		c, removed = now, nowRemoved
	}
	if decided != nil {
		for _, id := range removed {
			if !slices.Contains(decided, id) {
				t.unmarkDead(componentKeys(c))
				return Component{}, nil, "", fmt.Errorf("%w: %q holds %s", ErrRemovesMore, trunk, id)
			}
		}
	}
	token := removalToken()
	if err := t.writeRemovalPlan(c, token); err != nil {
		return Component{}, nil, "", err
	}
	return c, removed, token, nil
}

func (t *Trunks) readRemovalSet(trunk string, recursive bool) (Component, []TrunkID, error) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return Component{}, nil, err
	}
	defer endRead()
	return t.removalSet(trunk, recursive)
}

func sameComponent(a, b Component) bool {
	key := func(n ComponentNode) string { return n.Key }
	x, y := slices.Clone(a.Nodes), slices.Clone(b.Nodes)
	slices.SortFunc(x, func(p, q ComponentNode) int { return strings.Compare(key(p), key(q)) })
	slices.SortFunc(y, func(p, q ComponentNode) int { return strings.Compare(key(p), key(q)) })
	return a.Main == b.Main && slices.Equal(x, y)
}

func (t *Trunks) removalSet(trunk string, recursive bool) (Component, []TrunkID, error) {
	foundKey, ok := "", false
	for key, n := range t.idx.All() {
		if n.Trunk != trunk {
			continue
		}
		if n.IsRoot {
			return Component{}, nil, fmt.Errorf("xwal: cannot remove the root trunk %q", trunk)
		}
		if p := t.node(n.From); p == nil || p.Trunk != trunk {
			foundKey, ok = key, true
			break
		}
	}
	if !ok {
		return Component{}, nil, fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}

	sub := map[string]bool{}
	var keys []string
	kids := t.idx.ChildIndex()
	var walk func(string)
	walk = func(key string) {
		n := t.node(key)
		if n == nil {
			return
		}
		keys = append(keys, key)
		if n.Trunk != "" {
			sub[n.Trunk] = true
		}
		for _, c := range kids[key] {
			walk(c)
		}
	}
	walk(foundKey)
	delete(sub, trunk)
	if len(sub) > 0 && !recursive {
		return Component{}, nil, fmt.Errorf("xwal: trunk %q has %d live branch(es); remove recursively to take them too", trunk, len(sub))
	}
	removed := []TrunkID{trunk}
	for id := range sub {
		removed = append(removed, id)
	}
	return t.componentOfLocked(keys), removed, nil
}

func (t *Trunks) awaitPublishesInFlight() {
	t.mu.Lock()
	t.mu.Unlock()
}
