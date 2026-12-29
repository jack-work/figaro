package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
)

type ariaHub struct {
	id string

	wake   func(ctx context.Context, id, method string) (figaro.AgentServer, error)
	read   func(ctx context.Context, id, method string, params json.RawMessage) (v any, ok bool, err error)
	write  func(ctx context.Context, id, method string, params json.RawMessage) (v any, ok bool, err error)
	dress  func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
	access func(ctx context.Context, id string, params json.RawMessage) *rpc.FormAccess
	view   func(id string) *rpc.FormView
	kind   string

	used     time.Time
	requests int

	mu        sync.Mutex
	followers map[*follower]channels
	agent     figaro.AgentServer
	closed    bool
}

func newAriaHub(id string) *ariaHub {
	return &ariaHub{id: id, followers: map[*follower]channels{}}
}

func (hb *ariaHub) add(f *follower, ch channels) bool {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	if hb.closed {
		return false
	}
	hb.followers[f] = ch
	return true
}

func (hb *ariaHub) remove(f *follower) {
	hb.mu.Lock()
	delete(hb.followers, f)
	hb.mu.Unlock()
}

func (hb *ariaHub) targets(ch channels) []*follower {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	out := make([]*follower, 0, len(hb.followers))
	for f, wants := range hb.followers {
		if wants&ch != 0 {
			out = append(out, f)
		}
	}
	return out
}

func (hb *ariaHub) Notify(method string, params any) error {
	targets := hb.targets(channelOf(method))
	if len(targets) == 0 {
		return nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	raw, err = rpc.WithAria(raw, hb.id)
	if err != nil {
		return err
	}
	var firstErr error
	for _, f := range targets {
		if err := f.notify(method, raw); err != nil && firstErr == nil && !errors.As(err, new(*fellBehind)) {
			firstErr = err
		}
	}
	return firstErr
}

func (hb *ariaHub) bind(agent subscribableAgent) func() {
	hb.mu.Lock()
	hb.agent = agent
	hb.mu.Unlock()

	unsub := agent.Subscribe(hb)
	return func() {
		unsub()
		hb.mu.Lock()
		hb.agent = nil
		hb.mu.Unlock()
	}
}

func (hb *ariaHub) boundAgent() figaro.AgentServer {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	return hb.agent
}

func (hb *ariaHub) Attached() int {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	return len(hb.followers)
}

func (hb *ariaHub) closeIfAlone() bool {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	if len(hb.followers) > 0 || hb.agent != nil {
		return false
	}
	hb.closed = true
	return true
}

func (hb *ariaHub) Close() {
	hb.mu.Lock()
	if hb.closed {
		hb.mu.Unlock()
		return
	}
	hb.closed = true
	hb.mu.Unlock()
	targets := hb.targets(allChannels)
	hb.mu.Lock()
	hb.followers = map[*follower]channels{}
	hb.mu.Unlock()
	raw, _ := json.Marshal(rpc.AriaClosed{FigaroID: hb.id})
	for _, f := range targets {
		f.forget(hb)
		_ = f.notify(rpc.MethodAriaClosed, raw)
	}
}

func (hb *ariaHub) holds(f *follower) bool {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	_, ok := hb.followers[f]
	return ok
}

func (hb *ariaHub) release(f *follower) {
	hb.mu.Lock()
	_, held := hb.followers[f]
	delete(hb.followers, f)
	hb.mu.Unlock()
	if held {
		f.forget(hb)
	}
}

func (hb *ariaHub) evict(f *follower) {
	hb.mu.Lock()
	_, held := hb.followers[f]
	delete(hb.followers, f)
	hb.mu.Unlock()
	if !held {
		return
	}
	f.forget(hb)
	raw, _ := json.Marshal(rpc.AriaClosed{FigaroID: hb.id})
	_ = f.notify(rpc.MethodAriaClosed, raw)
}

func (hb *ariaHub) drop() {
	hb.mu.Lock()
	hb.closed = true
	targets := make([]*follower, 0, len(hb.followers))
	for f := range hb.followers {
		targets = append(targets, f)
	}
	hb.followers = map[*follower]channels{}
	hb.mu.Unlock()
	for _, f := range targets {
		f.forget(hb)
	}
}

type subscribableAgent interface {
	figaro.AgentServer
	Subscribe(figaro.Notifier) func()
}

var errDormantMethod = errors.New("aria is dormant and this method needs a live agent")

func (hb *ariaHub) route(ctx context.Context, method string, params json.RawMessage) (any, error) {
	v, err := hb.routeTo(ctx, method, params)
	if err != nil || method != rpc.MethodForm || hb.access == nil {
		return v, err
	}
	var view *rpc.FormView
	if hb.view != nil {
		view = hb.view(hb.id)
	}
	return withPresentation(v, hb.access(ctx, hb.id, params), view), nil
}

func withPresentation(v any, a *rpc.FormAccess, view *rpc.FormView) any {
	switch r := v.(type) {
	case rpc.FormResponse:
		r.Access, r.View = a, view
		return r
	case *rpc.FormResponse:
		if r != nil {
			c := *r
			c.Access, c.View = a, view
			return &c
		}
	}
	return v
}

const slowReadAfter = 200 * time.Millisecond

func (hb *ariaHub) routeTo(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method != rpc.MethodRead && method != rpc.MethodForm {
		return hb.routeAny(ctx, method, params)
	}
	start, source := time.Now(), "disk"
	if agent := hb.boundAgent(); agent != nil {
		source = "agent not yet loaded"
		if agentHydrated(agent) {
			source = "agent"
		}
	}
	v, err := hb.routeAny(ctx, method, params)
	if took := time.Since(start); took >= slowReadAfter {
		slog.Info("slow read", "aria", hb.id, "method", method, "source", source, "ms", took.Milliseconds(), "err", err)
	}
	return v, err
}

func (hb *ariaHub) routeAny(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if hb.dress != nil {
		dressed, err := hb.dress(ctx, method, params)
		if err != nil {
			return nil, err
		}
		params = dressed
	}
	if agent := hb.boundAgent(); agent != nil {
		if hb.read == nil || method != rpc.MethodRead || agentHydrated(agent) {
			return agent.Handle(ctx, method, params)
		}
		if v, ok, err := hb.read(ctx, hb.id, method, params); ok && !agentHydrated(agent) {
			return v, err
		}
		return agent.Handle(ctx, method, params)
	}
	if hb.read != nil && !rpc.MethodNeedsAgent(method) {
		if v, ok, err := hb.read(ctx, hb.id, method, params); ok {
			return v, err
		}
	}
	if hb.write != nil {
		if v, ok, err := hb.write(ctx, hb.id, method, params); ok {
			return v, err
		}
	}
	if hb.kind == kindFormNode {
		return nil, fmt.Errorf("%s is a form, not a figaro: %s needs a turn loop and a form has none (bind it first)", hb.id, method)
	}
	if hb.wake == nil {
		return nil, errDormantMethod
	}
	agent, err := hb.wake(ctx, hb.id, method)
	if err != nil {
		return nil, fmt.Errorf("hub %s: wake: %w", hb.id, err)
	}
	if agent == nil {
		return nil, errDormantMethod
	}
	slog.Debug("hub woke aria", "aria", hb.id, "method", method)
	return agent.Handle(ctx, method, params)
}

func agentHydrated(agent figaro.AgentServer) bool {
	h, ok := agent.(interface{ Hydrated() bool })
	return !ok || h.Hydrated()
}

const kindFormNode = "form"
