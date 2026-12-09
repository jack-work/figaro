package angelus

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) boundByTheLiveBoard(live form.Snapshot, birth form.Patch) func(born form.Snapshot) (form.Patch, error) {
	return func(born form.Snapshot) (form.Patch, error) {
		set := map[string]json.RawMessage{}
		var drop []string
		for _, key := range authorityLeaves(born, live) {
			if _, chosen := birth.Entry(key); chosen || bornUnder(birth, key) || bornWithin(birth, key) {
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
			if key == "system.sandbox" && !has {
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

func bornWithin(birth form.Patch, key string) bool {
	for _, e := range birth.Entries() {
		if strings.HasPrefix(e.Key, key+".") {
			return true
		}
	}
	return false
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
