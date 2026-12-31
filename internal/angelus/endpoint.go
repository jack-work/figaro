package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/jkauthz"
	"github.com/jack-work/jkrpc"
)

type follower struct {
	srv      *jkrpc.Server
	protocol func() int

	mu     sync.Mutex
	hubs   map[*ariaHub]struct{}
	links  map[string]*peer.Link
	closed bool
}

type followerKey struct{}

func followerOf(ctx context.Context) *follower {
	f, _ := ctx.Value(followerKey{}).(*follower)
	return f
}

func (f *follower) notify(method string, params json.RawMessage) error {
	return f.srv.Notify(method, params)
}

func (f *follower) follow(hb *ariaHub, ch channels) bool { return f.join(hb, ch, true) }

func (f *follower) followUnlessFollowing(hb *ariaHub) bool { return f.join(hb, allChannels, false) }

func (f *follower) join(hb *ariaHub, ch channels, replace bool) (joined bool) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return false
	}
	_, already := f.hubs[hb]
	if already && !replace {
		f.mu.Unlock()
		return false
	}
	f.hubs[hb] = struct{}{}
	f.mu.Unlock()
	if !hb.add(f, ch) {
		f.forget(hb)
		return false
	}
	return !already
}

func (f *follower) unfollow(id string) bool {
	f.mu.Lock()
	var held []*ariaHub
	for hb := range f.hubs {
		if hb.id == id {
			held = append(held, hb)
			delete(f.hubs, hb)
		}
	}
	f.mu.Unlock()
	for _, hb := range held {
		hb.remove(f)
	}
	return len(held) > 0
}

func (f *follower) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *follower) forget(hb *ariaHub) {
	f.mu.Lock()
	delete(f.hubs, hb)
	f.mu.Unlock()
}

func (f *follower) close() {
	f.mu.Lock()
	f.closed = true
	hubs := make([]*ariaHub, 0, len(f.hubs))
	for hb := range f.hubs {
		hubs = append(hubs, hb)
	}
	links := f.links
	f.hubs, f.links = nil, nil
	f.mu.Unlock()
	for _, hb := range hubs {
		hb.remove(f)
	}
	for _, l := range links {
		l.Close()
	}
}

type renewableLink interface {
	Node() string
	Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}

var linkRenewTimeout = 5 * time.Second

func (f *follower) present(ctx context.Context, token string) {
	f.mu.Lock()
	links := make([]renewableLink, 0, len(f.links))
	for _, l := range f.links {
		links = append(links, l)
	}
	f.mu.Unlock()
	params, err := json.Marshal(rpc.PresentRequest{Token: token})
	if err != nil {
		return
	}
	renewLinks(ctx, links, params)
}

func renewLinks(ctx context.Context, links []renewableLink, params json.RawMessage) {
	var wg sync.WaitGroup
	for _, l := range links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			callCtx, cancel := context.WithTimeout(ctx, linkRenewTimeout)
			defer cancel()
			if _, err := l.Call(callCtx, rpc.MethodEndpointPresent, params); err != nil {
				slog.Warn("endpoint.present on a forwarded link failed; it ends at its old expiry", "node", l.Node(), "err", err)
			}
		}()
	}
	wg.Wait()
}

func (f *follower) link(ctx context.Context, d *peer.Dialer, node string, p rpc.Passage) (*peer.Link, error) {
	f.mu.Lock()
	l, ok := f.links[node]
	f.mu.Unlock()
	if ok {
		select {
		case <-l.Done():
			l.Close()
		default:
			return l, nil
		}
	}
	fresh, err := d.Open(ctx, node, p, func(method string, params json.RawMessage) {
		f.notify(rpc.Protocol1Relay(method, f.connProtocol()), params)
	})
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		fresh.Close()
		return nil, fmt.Errorf("connection closed")
	}
	if cur, ok := f.links[node]; ok && cur != l {
		fresh.Close()
		return cur, nil
	}
	if f.links == nil {
		f.links = map[string]*peer.Link{}
	}
	f.links[node] = fresh
	return fresh, nil
}

type Admit func(ctx context.Context, conn net.Conn) (context.Context, error)

func (a *Angelus) cliAdmit() Admit {
	admit := authz.Admit
	if a.Peercred != nil {
		admit = a.Peercred.Admit
	}
	return func(ctx context.Context, conn net.Conn) (context.Context, error) {
		if _, pid, err := authz.PeerCred(conn); err == nil && int(pid) == os.Getpid() {
			return authz.WithSubject(ctx, jkauthz.Subject{Principal: a.owner()}), nil
		}
		return admit(ctx, conn)
	}
}

func (a *Angelus) Serve(ctx context.Context, ln net.Listener, endpoint authz.Endpoint, admit Admit) error {
	if admit == nil {
		admit = authz.Admit
	}
	leave, ok := a.enterEndpoint("endpoint "+endpoint.String(), ln)
	if !ok {
		return errStopping
	}
	defer leave()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			slog.Warn("endpoint accept", "err", err)
			continue
		}
		go a.admitConn(ctx, conn, endpoint, admit)
	}
}

func (a *Angelus) admitConn(ctx context.Context, conn net.Conn, endpoint authz.Endpoint, admit Admit) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cctx, err := admit(ctx, conn)
	if err == nil {
		err = a.seat(cctx, endpoint)
	}
	if err != nil {
		if peer.IsLeftAlready(err) {
			slog.Info("endpoint answered a node that left", "err", err)
		} else {
			slog.Warn("endpoint refused connection", "endpoint", endpoint.String(), "err", err)
		}
		conn.Close()
		return
	}
	a.handleConn(cctx, endpoint, conn)
}

type unseated struct {
	endpoint authz.Endpoint
	subject  jkauthz.Principal
}

func (e *unseated) Error() string {
	return fmt.Sprintf("the %s endpoint seats only a subject the policy binds to a role, and %s holds none", e.endpoint, e.subject)
}

func (a *Angelus) seat(ctx context.Context, endpoint authz.Endpoint) error {
	if !endpoint.SeatsOnlyPolicySubjects() {
		return nil
	}
	sub, err := authz.SubjectOf(ctx)
	if err != nil {
		return err
	}
	if !a.holdsRole(sub) {
		return &unseated{endpoint: endpoint, subject: sub.Principal}
	}
	return nil
}

func (a *Angelus) holdsRole(sub jkauthz.Subject) bool {
	if a.Policies == nil {
		return authz.IsOwner(a.owner(), sub)
	}
	return a.Policies.HoldsRole(sub)
}

func (a *Angelus) handleConn(ctx context.Context, endpoint authz.Endpoint, conn io.ReadWriteCloser) {
	ctx = authz.WithEndpoint(ctx, endpoint)
	ctx = rpc.WithConnProtocol(ctx, rpc.HellolessProtocol)
	if a.Handlers == nil {
		conn.Close()
		return
	}
	life := lifeOf(ctx)
	if life == nil {
		life = newLifetime(0, "", nil)
		ctx = context.WithValue(ctx, lifeKey{}, life)
	}
	life.settle(ctx)
	out := newOutbox(conn, a.outboxBudget(), func(err error) {
		slog.Warn("endpoint dropped a follower", "endpoint", endpoint.String(), "err", err)
		endWith(conn, err)
	})
	defer out.Close()
	f := &follower{hubs: map[*ariaHub]struct{}{}, protocol: func() int { return rpc.ConnProtocol(ctx) }}
	rc := jkrpc.NewConn(capFrames(out, maxEndpointFrame))
	f.srv = jkrpc.NewServer(rc, a.Handlers)
	defer f.close()

	done := make(chan struct{})
	go func() {
		if err := serveRequests(context.WithValue(ctx, followerKey{}, f), rc, a.Handlers); errors.Is(err, errFrameTooLarge) || errors.Is(err, errFrameNames) {
			slog.Warn("endpoint closed a connection", "endpoint", endpoint.String(), "err", err)
		}
		close(done)
	}()
	for {
		due, why, moved, end := life.next()
		var lapsed <-chan time.Time
		var timer *time.Timer
		if !due.IsZero() {
			timer = time.NewTimer(time.Until(due))
			lapsed = timer.C
		}
		select {
		case <-done:
		case <-moved:
			if timer != nil {
				timer.Stop()
			}
			continue
		case <-lapsed:
			_ = f.srv.Notify(rpc.Protocol1LapseMethod(rpc.ConnProtocol(ctx)), rpc.EndpointLapsed{Reason: why, AfterMS: time.Since(life.born).Milliseconds()})
			out.drain(lapseNoticeGrace)
			if end != nil {
				end(errors.New(why))
			}
			f.srv.Stop()
		case <-ctx.Done():
			if shut := endpointShut(ctx); shut != nil {
				_ = f.srv.Notify(rpc.Protocol1LapseMethod(rpc.ConnProtocol(ctx)), rpc.EndpointLapsed{Reason: shut.Reason})
				out.drain(shut.noticeGrace())
			}
			f.srv.Stop()
		}
		if timer != nil {
			timer.Stop()
		}
		return
	}
}

const (
	lapseNoticeGrace = 2 * time.Second
	stopNoticeGrace  = 250 * time.Millisecond
	stoppingReason   = "daemon stopping"
)

type reasonedCloser interface {
	closeWith(reason error) error
}

func endWith(conn io.Closer, reason error) {
	if r, ok := conn.(reasonedCloser); ok {
		r.closeWith(reason)
		return
	}
	conn.Close()
}

type lifetime struct {
	born   time.Time
	maxAge time.Duration
	ageWhy string
	end    context.CancelCauseFunc

	mu    sync.Mutex
	due   time.Time
	why   string
	moved chan struct{}
}

type lifeKey struct{}

func newLifetime(maxAge time.Duration, ageWhy string, end context.CancelCauseFunc) *lifetime {
	return &lifetime{born: time.Now(), maxAge: maxAge, ageWhy: ageWhy, end: end, moved: make(chan struct{})}
}

func lifeOf(ctx context.Context) *lifetime {
	l, _ := ctx.Value(lifeKey{}).(*lifetime)
	return l
}

func (l *lifetime) settle(ctx context.Context) {
	var due time.Time
	var why string
	if l.maxAge > 0 {
		due, why = l.born.Add(l.maxAge), l.ageWhy
	}
	if exp, ok := authz.ExpiryOf(ctx); ok && (due.IsZero() || exp.Before(due)) {
		due, why = exp, webTokenReason
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if due.Equal(l.due) && why == l.why {
		return
	}
	l.due, l.why = due, why
	close(l.moved)
	l.moved = make(chan struct{})
}

func (l *lifetime) next() (time.Time, string, <-chan struct{}, context.CancelCauseFunc) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.due, l.why, l.moved, l.end
}

func (f *follower) connProtocol() int {
	if f.protocol == nil {
		return rpc.ProtocolVersion
	}
	return f.protocol()
}
