package angelus

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) boundByTheLiveBoard(parent string, birth form.Patch) func(born form.Snapshot) (form.Patch, error) {
	return func(born form.Snapshot) (form.Patch, error) {
		live, err := h.angelus.Backend.FormState(parent)
		if err != nil {
			return form.Patch{}, err
		}
		set := map[string]json.RawMessage{}
		var drop []string
		for _, key := range authorityLeaves(born, live) {
			if _, chosen := birth.Entry(key); chosen || bornUnder(birth, key) {
				continue
			}
			if key == form.ChildPolicyKey {
				if policy, changed, err := policyNoWiderThanNow(born, live, birth); err != nil {
					return form.Patch{}, err
				} else if changed && policy == nil {
					drop = append(drop, key)
				} else if changed {
					set[key] = policy
				}
				continue
			}
			have, had := born.Get(key)
			now, has := live.Get(key)
			if heldToTheHolder(key) {
				if h.lifetimeShortened(key, live, born) {
					continue
				}
				if has {
					set[key] = now
				} else if had {
					drop = append(drop, key)
				}
				continue
			}
			if anUnboxedParentLeavesTheCutsBox(key, has) {
				continue
			}
			want, keep := noWiderThanNow(have, had, now, has)
			if key == form.ScopesKey && had && has && !form.NewValue(have).Equal(form.NewValue(now)) && h.angelus.Policies != nil {
				if both, err := h.angelus.Policies.NarrowerScopes(have, now); err == nil {
					want = both
				}
			}
			switch {
			case !keep && had:
				drop = append(drop, key)
			case keep && (!had || !form.NewValue(have).Equal(form.NewValue(want))):
				set[key] = want
			}
		}
		if len(set) == 0 && len(drop) == 0 {
			return form.Patch{}, nil
		}
		return form.Build(born, set, drop), nil
	}
}

func authorityLeaves(snaps ...form.Snapshot) []string {
	var keys []string
	for _, s := range snaps {
		for key := range s.All() {
			if !strings.HasPrefix(key, "system.") || slices.Contains(keys, key) {
				continue
			}
			if strings.HasPrefix(key, form.ChildPolicyKey+".") {
				key = form.ChildPolicyKey
			}
			if slices.Contains(keys, key) {
				continue
			}
			if w := form.WriterOf(key); w == form.WriterOwner || w == form.WriterLineage {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func heldToTheHolder(key string) bool {
	return key == store.SystemTTLKey || key == store.SystemKeepaliveKey
}

func anUnboxedParentLeavesTheCutsBox(key string, liveHas bool) bool {
	return key == "system.sandbox" && !liveHas
}

func policyNoWiderThanNow(born, live form.Snapshot, birth form.Patch) (json.RawMessage, bool, error) {
	var was, now map[string]json.RawMessage
	if raw, ok := born.Get(form.ChildPolicyKey); ok {
		if err := json.Unmarshal(raw, &was); err != nil {
			return nil, false, err
		}
	}
	if raw, ok := live.Get(form.ChildPolicyKey); ok {
		if err := json.Unmarshal(raw, &now); err != nil {
			return nil, false, err
		}
	}
	chosen := map[string]bool{}
	for _, e := range birth.Entries() {
		if leaf, ok := strings.CutPrefix(e.Key, form.ChildPolicyKey+"."); ok {
			chosen[leaf] = true
		}
	}
	out := map[string]json.RawMessage{}
	for k, v := range now {
		if !chosen[k] {
			out[k] = v
		}
	}
	for k := range chosen {
		if v, ok := was[k]; ok {
			out[k] = v
		}
	}
	if maps.EqualFunc(out, was, func(a, b json.RawMessage) bool { return form.NewValue(a).Equal(form.NewValue(b)) }) {
		return nil, false, nil
	}
	if len(out) == 0 {
		return nil, true, nil
	}
	raw, err := json.Marshal(out)
	return raw, true, err
}

func bornUnder(birth form.Patch, key string) bool {
	for _, e := range birth.Entries() {
		if strings.HasPrefix(key, e.Key+".") {
			return true
		}
	}
	return false
}

func noWiderThanNow(have json.RawMessage, had bool, now json.RawMessage, has bool) (json.RawMessage, bool) {
	if !has {
		return nil, false
	}
	if !had {
		return now, true
	}
	var a, b []json.RawMessage
	if json.Unmarshal(have, &a) == nil && json.Unmarshal(now, &b) == nil {
		both := []json.RawMessage{}
		for _, x := range a {
			if slices.ContainsFunc(b, func(y json.RawMessage) bool { return form.NewValue(x).Equal(form.NewValue(y)) }) {
				both = append(both, x)
			}
		}
		out, _ := json.Marshal(both)
		return out, true
	}
	var m, n float64
	if json.Unmarshal(have, &m) == nil && json.Unmarshal(now, &n) == nil {
		if m < n {
			return have, true
		}
		return now, true
	}
	return now, true
}
