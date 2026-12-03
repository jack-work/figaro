package angelus

import (
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/sandbox"
)

func (a *Angelus) pathGrants(id string, now time.Time) ([]sandbox.Grant, error) {
	snap, err := a.Backend.FormState(id)
	if err != nil {
		return nil, err
	}
	all, err := form.PathGrants(snap)
	if err != nil {
		return nil, err
	}
	roles, ready := a.roles()
	if !ready {
		forms, err := a.scanRoleForms()
		if err != nil {
			return nil, err
		}
		roles = newRoleSet(forms)
	}
	for _, role := range roles.holding(id) {
		rsnap, err := a.Backend.FormState(role)
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", role, err)
		}
		held, err := form.PathGrants(rsnap)
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", role, err)
		}
		all = append(all, held...)
	}
	host, _ := os.Hostname()
	live := form.LivePathGrants(all, host, now)
	out := make([]sandbox.Grant, len(live))
	for i, g := range live {
		out[i] = sandbox.Grant{Path: g.Path, Write: g.Write(), Until: g.Until, Node: g.Node}
	}
	return out, nil
}

func (a *Angelus) grantsOf(id string) func() ([]sandbox.Grant, error) {
	return func() ([]sandbox.Grant, error) { return a.pathGrants(id, time.Now()) }
}

type renewer interface{ Renew() error }

type liveBoxes struct {
	mu sync.Mutex
	m  map[string]renewer
}

func (l *liveBoxes) opened(id string, box sandbox.Sandbox) func() {
	r, ok := box.(renewer)
	if !ok {
		return func() {}
	}
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]renewer{}
	}
	l.m[id] = r
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		if l.m[id] == r {
			delete(l.m, id)
		}
		l.mu.Unlock()
	}
}

func (l *liveBoxes) renew(ids []string) {
	l.mu.Lock()
	var due []renewer
	for _, id := range ids {
		if r, ok := l.m[id]; ok {
			due = append(due, r)
		}
	}
	l.mu.Unlock()
	for _, r := range due {
		if err := r.Renew(); err != nil {
			slog.Warn("grants changed: the box session did not end", "err", err)
		}
	}
}
