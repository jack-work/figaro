package peer

import (
	"crypto/x509"
	"log/slog"
	"maps"
	"sync"
	"time"
)

type Sighting struct {
	Version  uint64
	Policy   uint64
	At       time.Time
	LeafLife time.Duration
}

type outage struct {
	till time.Time
	why  error
}

type Versions struct {
	mu    sync.Mutex
	seen  map[string]Sighting
	down  map[string]outage
	drift func(node string)
}

func (v *Versions) OnDrift(fn func(node string)) {
	v.mu.Lock()
	v.drift = fn
	v.mu.Unlock()
}

func (v *Versions) Saw(node string, theirs, ours, policy uint64) {
	if v == nil {
		return
	}
	v.mu.Lock()
	prev, had := v.seen[node]
	if v.seen == nil {
		v.seen = map[string]Sighting{}
	}
	v.seen[node] = Sighting{Version: theirs, Policy: policy, At: time.Now(), LeafLife: prev.LeafLife}
	delete(v.down, node)
	drift := v.drift
	v.mu.Unlock()
	switch {
	case theirs == ours:
	case drift != nil:
		drift(node)
	case !had || prev.Version != theirs:
		slog.Warn("troupe membership version differs", "node", node, "theirs", theirs, "ours", ours)
	}
}

func (v *Versions) failed(node string, why error, rest time.Duration) {
	if v == nil || rest <= 0 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.down == nil {
		v.down = map[string]outage{}
	}
	v.down[node] = outage{till: time.Now().Add(rest), why: why}
}

func (v *Versions) Down(node string) (time.Duration, error) {
	if v == nil {
		return 0, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	o := v.down[node]
	left := time.Until(o.till)
	if left <= 0 {
		return 0, nil
	}
	return left, o.why
}

func (v *Versions) Presented(node string, leaf *x509.Certificate) {
	if v == nil || leaf == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]Sighting{}
	}
	s := v.seen[node]
	s.LeafLife = leaf.NotAfter.Sub(leaf.NotBefore)
	v.seen[node] = s
}

func (v *Versions) Seen(node string) (Sighting, bool) {
	if v == nil {
		return Sighting{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.seen[node]
	return s, ok
}

func (v *Versions) All() map[string]Sighting {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return maps.Clone(v.seen)
}
