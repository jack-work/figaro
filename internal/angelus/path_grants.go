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
	held, err := a.rolesHeldBy(id)
	if err != nil {
		return nil, err
	}
	for _, role := range held {
		if meta, _ := a.Backend.Meta(role); meta != nil && (meta.ReapedAtMS > 0 || meta.RetiredAtMS > 0) {
			continue
		}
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

type holderIndex interface {
	RolesHeldBy(target string) ([]string, bool)
}

func (a *Angelus) rolesHeldBy(id string) ([]string, error) {
	if idx, ok := a.Backend.(holderIndex); ok {
		if held, ready := idx.RolesHeldBy(id); ready {
			return held, nil
		}
	}
	forms, err := a.scanRoleForms()
	if err != nil {
		return nil, err
	}
	return newRoleSet(forms).holding(id), nil
}

func (a *Angelus) grantsOf(id string) func() ([]sandbox.Grant, error) {
	return func() ([]sandbox.Grant, error) {
		gs, err := a.pathGrants(id, time.Now())
		if err != nil {
			slog.Error("box.open: the figaro's grants cannot be read", "figaro", id, "err", err)
			return nil, err
		}
		slog.Info("box.open", "figaro", id, "grants", len(gs))
		return gs, nil
	}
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
