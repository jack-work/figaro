package box

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/jkrpc"
)

const (
	dialTimeout = 5 * time.Second
	openTimeout = 30 * time.Second
	seenCap     = 256 * 1024
)

var lostResult = sandbox.Result{ExitCode: -1}

type Provider struct {
	Name   string
	Socket string
}

func (p Provider) Open(ctx context.Context, spec sandbox.Spec) (sandbox.Sandbox, error) {
	b := &Box{prov: p, spec: spec}
	l, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	b.cur = l
	return b, nil
}

func (p Provider) KillScope(ctx context.Context, figaro string) (int, bool, error) {
	b := &Box{prov: p, spec: sandbox.Spec{Figaro: figaro}}
	l, err := b.dial(ctx)
	if err != nil {
		return 0, false, err
	}
	defer l.rpc.Close()
	var out endResp
	err = l.rpc.Call(ctx, mEnd, struct{}{}, &out)
	var coded *jkrpc.Error
	if errors.As(err, &coded) && coded.Code == methodNotFound {
		var n int
		err = l.rpc.Call(ctx, mReap, struct{}{}, &n)
		return n, false, fromWire(err)
	}
	return out.Killed, out.Contained, fromWire(err)
}

func (p Provider) ToolCgroups(ctx context.Context) (string, error) {
	rpc, err := p.connect(ctx, nil)
	if err != nil {
		return "", err
	}
	defer rpc.Close()
	var out toolsResp
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	if err := rpc.Call(ctx, mTools, struct{}{}, &out); err != nil {
		return "", fmt.Errorf("box %s: %w", p.Name, fromWire(err))
	}
	return out.Cgroups, nil
}

func (p Provider) Running(ctx context.Context, figaro string) (int, error) {
	b := &Box{prov: p, spec: sandbox.Spec{Figaro: figaro}}
	l, err := b.dial(ctx)
	if err != nil {
		return 0, err
	}
	defer l.rpc.Close()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	var all []sandbox.SessionInfo
	if err := l.rpc.Call(ctx, mList, struct{}{}, &all); err != nil {
		return 0, fromWire(err)
	}
	n := 0
	for _, s := range all {
		if s.EndedAt.IsZero() {
			n++
		}
	}
	return n, nil
}

func (p Provider) connect(ctx context.Context, notify func(string, json.RawMessage)) (*jkrpc.Client, error) {
	d := net.Dialer{Timeout: dialTimeout}
	nc, err := dialSocket(ctx, &d, p.Socket)
	if err != nil {
		return nil, fmt.Errorf("box %s: %w", p.Name, err)
	}
	return jkrpc.NewClient(jkrpc.NewConn(nc), notify), nil
}

type Box struct {
	prov Provider
	spec sandbox.Spec
	seq  atomic.Uint64
	mu   sync.Mutex
	cur  *link
	past []*link
	ws   string
	iso  sandbox.Isolation
	shut bool
}

type link struct {
	rpc   *jkrpc.Client
	mu    sync.Mutex
	procs map[string]*proc
	lost  bool
	spent atomic.Bool
}

func (l *link) gone() bool {
	select {
	case <-l.rpc.Done():
		return true
	default:
		return false
	}
}

func (b *Box) dial(ctx context.Context) (*link, error) {
	l := &link{procs: map[string]*proc{}}
	var err error
	if l.rpc, err = b.prov.connect(ctx, l.notify); err != nil {
		return nil, err
	}
	go func() {
		<-l.rpc.Done()
		l.drop(b.prov)
	}()
	var resp openResp
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	if err := l.rpc.Call(ctx, mOpen, openReq{Scope: b.spec.Figaro, Workspace: b.spec.Workspace, Env: b.spec.Env}, &resp); err != nil {
		l.rpc.Close()
		return nil, fmt.Errorf("box %s: open: %w", b.prov.Name, fromWire(err))
	}
	resp.Isolation.Provider = "box"
	b.mu.Lock()
	b.ws, b.iso = resp.Workspace, resp.Isolation
	b.mu.Unlock()
	return l, nil
}

func (l *link) notify(method string, params json.RawMessage) {
	switch method {
	case nChunk:
		var n chunkNote
		if json.Unmarshal(params, &n) == nil {
			if p := l.proc(n.Handle); p != nil {
				p.push(n.Data, nil)
			}
		}
	case nExit:
		var n exitNote
		if json.Unmarshal(params, &n) == nil {
			if p := l.proc(n.Handle); p != nil {
				l.forget(n.Handle)
				p.push(nil, &n.Result)
			}
		}
	}
}

func (l *link) proc(h string) *proc {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.procs[h]
}

func (l *link) track(h string, p *proc) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost {
		return false
	}
	l.procs[h] = p
	return true
}

func (l *link) forget(h string) {
	l.mu.Lock()
	delete(l.procs, h)
	l.mu.Unlock()
}

func (l *link) drop(p Provider) {
	l.mu.Lock()
	l.lost = true
	procs := l.procs
	l.procs = nil
	for h, pr := range procs {
		if !pr.accepted {
			delete(procs, h)
		}
	}
	l.mu.Unlock()
	for _, pr := range procs {
		pr.lose(p)
	}
}

func (l *link) accept(p *proc) {
	l.mu.Lock()
	p.accepted = true
	lost := l.lost
	l.mu.Unlock()
	if lost {
		p.lose(p.box.prov)
	}
}

func (p *proc) lose(by Provider) {
	p.push([]byte(fmt.Sprintf("\nbox %s: lost the connection to %s\n", by.Name, by.Socket)), &lostResult)
}

func (b *Box) link(ctx context.Context) (*link, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.shut {
		return nil, fmt.Errorf("box %s: closed", b.prov.Name)
	}
	if !b.cur.spent.Load() && !b.cur.gone() {
		return b.cur, nil
	}
	b.mu.Unlock()
	l, err := b.dial(ctx)
	b.mu.Lock()
	if err != nil {
		return nil, err
	}
	if b.shut {
		l.rpc.Close()
		return nil, fmt.Errorf("box %s: closed", b.prov.Name)
	}
	if !b.cur.spent.Load() && !b.cur.gone() {
		l.rpc.Close()
		return b.cur, nil
	}
	b.past = slices.DeleteFunc(append(b.past, b.cur), (*link).gone)
	b.cur = l
	return b.cur, nil
}

const sendTries = 4

func (b *Box) send(ctx context.Context, try func(*link) error) error {
	var refused error
	for range sendTries {
		l, err := b.link(ctx)
		if err != nil {
			return err
		}
		if err = try(l); !undelivered(err) {
			return fromWire(err)
		}
		l.spent.Store(true)
		refused = err
	}
	return refused
}

func (b *Box) call(ctx context.Context, method string, params, result any) error {
	return b.send(ctx, func(l *link) error { return l.rpc.Call(ctx, method, params, result) })
}

var errClosed = errors.New("connection closed")

func undelivered(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.HasPrefix(msg, "send: ") || msg == errClosed.Error()
}

func (b *Box) handle() string { return "h" + strconv.FormatUint(b.seq.Add(1), 10) }

func (b *Box) launch(ctx context.Context, method string, req sandbox.ExecRequest, sessionID string) (*proc, procResp, error) {
	h := b.handle()
	p := newProc(b, h, req.OnChunk)
	var resp procResp
	var params any = wireExec(h, req)
	if sessionID != "" {
		params = procReq{Handle: h, Session: sessionID}
	}
	err := b.send(ctx, func(l *link) error {
		if !l.track(h, p) {
			return errClosed
		}
		if err := l.rpc.Call(ctx, method, params, &resp); err != nil {
			l.forget(h)
			return err
		}
		l.accept(p)
		return nil
	})
	if err != nil {
		p.push(nil, &lostResult)
		return nil, procResp{}, err
	}
	p.pty, p.session = resp.PTY, resp.Session
	return p, resp, nil
}

func (b *Box) Exec(ctx context.Context, req sandbox.ExecRequest) (sandbox.Process, error) {
	if req.Command == "" {
		return nil, errors.New("command is required")
	}
	p, _, err := b.launch(ctx, mExec, req, "")
	if err != nil {
		return nil, err
	}
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				b.call(context.Background(), mSignal, procReq{Handle: p.handle, Signal: sigClose}, nil)
			case <-p.done:
			}
		}()
	}
	return p, nil
}

func (b *Box) Sessions() sandbox.Sessions { return sessions{b} }
func (b *Box) FS() sandbox.FS             { return boxFS{b} }

func (b *Box) Isolation() sandbox.Isolation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.iso
}

func (b *Box) Workspace() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ws
}

func (b *Box) Close() error {
	b.mu.Lock()
	b.shut = true
	l, past := b.cur, b.past
	b.mu.Unlock()
	for _, p := range past {
		p.rpc.Close()
	}
	return l.rpc.Close()
}

type proc struct {
	box     *Box
	handle  string
	session string
	pty     bool
	onChunk func([]byte)

	accepted bool

	mu     sync.Mutex
	seen   []byte
	queue  [][]byte
	exit   *sandbox.Result
	wake   chan struct{}
	done   chan struct{}
	res    sandbox.Result
	closed bool
}

func newProc(b *Box, h string, onChunk func([]byte)) *proc {
	p := &proc{box: b, handle: h, onChunk: onChunk, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go p.pump()
	return p
}

func (p *proc) push(chunk []byte, exit *sandbox.Result) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if chunk != nil {
		p.queue = append(p.queue, chunk)
		p.seen = append(p.seen, chunk...)
		if len(p.seen) > seenCap {
			p.seen = append([]byte(nil), p.seen[len(p.seen)-seenCap:]...)
		}
	}
	if exit != nil {
		p.exit, p.closed = exit, true
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *proc) pump() {
	for range p.wake {
		p.mu.Lock()
		q, exit := p.queue, p.exit
		p.queue = nil
		p.mu.Unlock()
		for _, c := range q {
			if p.onChunk != nil {
				p.onChunk(c)
			}
		}
		if exit != nil {
			p.mu.Lock()
			rest := p.queue
			p.queue = nil
			p.mu.Unlock()
			for _, c := range rest {
				if p.onChunk != nil {
					p.onChunk(c)
				}
			}
			p.res = *exit
			close(p.done)
			return
		}
	}
}

func (p *proc) target() procReq {
	if p.session != "" {
		return procReq{Session: p.session}
	}
	return procReq{Handle: p.handle}
}

func (p *proc) signal(sig string) error {
	r := p.target()
	r.Signal = sig
	return p.box.call(context.Background(), mSignal, r, nil)
}

func (p *proc) Wait() sandbox.Result  { <-p.done; return p.res }
func (p *proc) Done() <-chan struct{} { return p.done }
func (p *proc) PTY() bool             { return p.pty }
func (p *proc) Interrupt() error      { return p.signal(sigInt) }

func (p *proc) Kill() error {
	select {
	case <-p.done:
		return nil
	default:
	}
	return p.signal(sigKill)
}

func (p *proc) Write(data []byte) (int, error) {
	r := p.target()
	r.Data = data
	var n int
	if err := p.box.call(context.Background(), mStdin, r, &n); err != nil {
		return 0, err
	}
	return n, nil
}

type session struct {
	*proc
	info sandbox.SessionInfo
}

func (s *session) ID() string { return s.session }

func (s *session) Info() sandbox.SessionInfo {
	var info sandbox.SessionInfo
	if err := s.box.call(context.Background(), mInfo, procReq{Session: s.session}, &info); err != nil {
		info = s.info
		select {
		case <-s.done:
			info.ExitCode, info.State = s.res.ExitCode, sandbox.SessionExited
			switch {
			case s.lost():
				info.State = sandbox.SessionKilled
			case s.res.TimedOut:
				info.State = sandbox.SessionTimedOut
			case s.res.Canceled:
				info.State = sandbox.SessionKilled
			}
		default:
		}
	}
	return info
}

func (s *session) lost() bool {
	select {
	case <-s.done:
		return s.res == lostResult
	default:
		return false
	}
}

func (s *session) Poll() []byte {
	var out dataResp
	s.box.call(context.Background(), mPoll, procReq{Session: s.session}, &out)
	return out.Data
}

func (s *session) Log() []byte {
	var out dataResp
	if err := s.box.call(context.Background(), mLog, procReq{Session: s.session}, &out); err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return append([]byte(nil), s.seen...)
	}
	return out.Data
}

type sessions struct{ b *Box }

func (v sessions) Start(req sandbox.ExecRequest) (sandbox.Session, error) {
	if req.Command == "" {
		return nil, errors.New("command is required")
	}
	p, resp, err := v.b.launch(context.Background(), mStart, req, "")
	if err != nil {
		return nil, err
	}
	return &session{proc: p, info: resp.Info}, nil
}

func (v sessions) Get(id string) (sandbox.Session, error) {
	p, resp, err := v.b.launch(context.Background(), mGet, sandbox.ExecRequest{}, id)
	if err != nil {
		return nil, err
	}
	return &session{proc: p, info: resp.Info}, nil
}

func (v sessions) List() []sandbox.SessionInfo {
	var out []sandbox.SessionInfo
	v.b.call(context.Background(), mList, struct{}{}, &out)
	return out
}

func (v sessions) Remove(id string) error {
	return v.b.call(context.Background(), mRemove, procReq{Session: id}, nil)
}

type boxFS struct{ b *Box }

const swapTries = 16

func (f boxFS) do(op, path string, req pathReq, out any) error {
	req.Path = path
	return pathErr(op, path, f.b.call(context.Background(), "box.fs."+op, req, out))
}

func (f boxFS) ReadFile(path string) ([]byte, error) {
	var out dataResp
	if err := f.do("read", path, pathReq{}, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (f boxFS) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return f.do("write", path, pathReq{Data: data, Perm: perm}, nil)
}

func (f boxFS) Stat(path string) (fs.FileInfo, error) {
	var out statResp
	if err := f.do("stat", path, pathReq{}, &out); err != nil {
		return nil, err
	}
	return fileInfo{out}, nil
}

func (f boxFS) MkdirAll(path string, perm fs.FileMode) error {
	return f.do("mkdirall", path, pathReq{Perm: perm}, nil)
}

func (f boxFS) Rename(oldpath, newpath string) error {
	return f.do("rename", oldpath, pathReq{To: newpath}, nil)
}

func (f boxFS) Update(path string, fn func(old []byte) ([]byte, error)) error {
	for range swapTries {
		old, err := f.ReadFile(path)
		if err != nil {
			return err
		}
		data, err := fn(old)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(old)
		err = f.do("swap", path, pathReq{Data: data, Old: sum[:]}, nil)
		if !errors.Is(err, errConflict) {
			return err
		}
	}
	return &fs.PathError{Op: "update", Path: path, Err: errConflict}
}
