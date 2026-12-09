package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/actor"
	"github.com/jack-work/figaro/sdk"
)

func ariaTurnRef(s string) (string, jumpTarget, string, bool) {
	s = strings.TrimRight(s, ".!?")
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || !looksLikeAriaID(s[:i]) {
		return "", jumpTarget{}, "", false
	}
	id, coord := s[:i], s[i+1:]
	turnText, _, _ := strings.Cut(coord, ".")
	turn, err := strconv.Atoi(turnText)
	if err != nil {
		return "", jumpTarget{}, "", false
	}
	if turn < 1 {
		return "", jumpTarget{}, s + ": turns start at 1", false
	}
	tg, err := parseJumpTarget(coord)
	if err != nil {
		return "", jumpTarget{}, s + ": " + err.Error(), false
	}
	return id, tg, "", true
}

type ariaVisit struct {
	spec   string
	at     *jumpTarget
	orElse visitFallback
}

type visitFallback struct {
	what string
	run  func(*transcript)
}

func openAsPath(text string) visitFallback {
	return visitFallback{what: "path open of " + text, run: func(t *transcript) {
		if t.openPath != nil {
			t.openPath(text)
		}
	}}
}

func (t *transcript) attendRef(text string, orElse visitFallback) bool {
	id, tg, why, ok := ariaTurnRef(text)
	if why != "" {
		t.note(why)
		return true
	}
	if !ok {
		return false
	}
	if t.visit == nil {
		t.note("this session cannot attend (no shell to bind)")
		return true
	}
	t.leaveVisual()
	t.visit(ariaVisit{spec: id, at: &tg, orElse: orElse})
	return true
}

func activateRow(iv itemView, id string) visitFallback {
	return visitFallback{what: "Enter on " + id, run: func(*transcript) { iv.Activate(id) }}
}

func (v *formView) leafString(id string) (string, bool) {
	if m, inner := v.split(id); m != nil {
		return m.view.leafString(inner)
	}
	path := valuePath(id)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, n := range v.rows {
		if n.path != path || !n.leaf() {
			continue
		}
		var s string
		if json.Unmarshal(n.value, &s) != nil {
			return "", false
		}
		return strings.TrimSpace(s), true
	}
	return "", false
}

type visitor struct {
	seq   atomic.Uint64
	moved uint64

	screen   func() uint64
	resolve  func(ctx context.Context, spec string) (string, sdk.Addr, error)
	reaped   func(ctx context.Context, ep sdk.Addr) (bool, error)
	attend   func(ctx context.Context, id string) (string, error)
	land     func(id string, tg jumpTarget) bool
	fallback func(run func(*transcript), still func() bool)
	note     func(msg string, err error)
}

type visitTicket struct{ n, screen uint64 }

func (v *visitor) ask() visitTicket {
	return visitTicket{n: v.seq.Add(1), screen: v.screen()}
}

type visitCheck uint8

const (
	visitCurrent visitCheck = iota
	visitSuperseded
	visitMoved
)

func (v *visitor) check(tk visitTicket) visitCheck {
	if v.seq.Load() != tk.n {
		return visitSuperseded
	}
	if now := v.screen(); now != tk.screen && now != v.moved {
		return visitMoved
	}
	return visitCurrent
}

func (v *visitor) visit(ctx context.Context, tk visitTicket, a ariaVisit) {
	switch v.check(tk) {
	case visitSuperseded:
		return
	case visitMoved:
		v.note(a.spec+": not attended, another figaro came on screen first", nil)
		return
	}
	id, ep, err := v.resolve(ctx, a.spec)
	if err != nil {
		if a.orElse.run != nil {
			why := visitCurrent
			v.fallback(a.orElse.run, func() bool {
				why = v.check(tk)
				return why == visitCurrent
			})
			if why == visitMoved {
				v.note(a.spec+": "+a.orElse.what+" dropped, another figaro came on screen first", nil)
			}
			return
		}
		v.note("", fmt.Errorf("attend: %w", err))
		return
	}
	reaped, err := v.reaped(ctx, ep)
	if err != nil {
		v.note("", fmt.Errorf("attend: reading %s: %w", ariaName(id), err))
		return
	}
	if reaped {
		v.note("", errors.New(ariaName(id)+" was reaped, so not attended (figaro reaped restore "+ariaName(id)+")"))
		return
	}
	msg, err := v.attend(ctx, id)
	v.moved = v.screen()
	if err != nil {
		v.note("", err)
		return
	}
	if a.at != nil && v.seq.Load() == tk.n && !v.land(id, *a.at) {
		msg += "; another figaro took the screen, so no jump to " + a.at.String()
	}
	v.note(msg, nil)
}

func (in *interactiveInput) newVisitor() *visitor {
	return &visitor{
		screen:  func() uint64 { return atomic.LoadUint64(&in.subjectGen) },
		resolve: in.resolve,
		reaped:  ariaWasReaped,
		attend:  in.attendNote,
		land:    in.landOn,
		fallback: func(run func(*transcript), still func() bool) {
			in.mu.Lock()
			defer in.mu.Unlock()
			if !still() {
				return
			}
			run(in.lt.tr)
			in.lt.renderNow()
		},
		note: func(msg string, err error) {
			if err != nil {
				in.noteErr(wireErrorText(err))
				return
			}
			in.note(msg)
		},
	}
}

type visitRequest struct {
	tk visitTicket
	a  ariaVisit
}

type visits struct {
	v *visitor
	q *actor.Queue[visitRequest]
}

func newVisits(life context.Context, v *visitor, ctxFor func() (context.Context, context.CancelFunc)) *visits {
	return &visits{v: v, q: actor.Start(life, func(r visitRequest) {
		ctx, cancel := ctxFor()
		defer cancel()
		v.visit(ctx, r.tk, r.a)
	}, nil)}
}

func (vs *visits) ask(a ariaVisit) {
	if a.spec == "" {
		return
	}
	vs.q.Send(visitRequest{tk: vs.v.ask(), a: a})
}

func (in *interactiveInput) startVisits(life context.Context) *visits {
	return newVisits(life, in.newVisitor(), func() (context.Context, context.CancelFunc) {
		ctx, cancel := commandContext()
		return withProgress(ctx, in.note), cancel
	})
}

func (in *interactiveInput) landOn(id string, tg jumpTarget) bool {
	in.mu.Lock()
	if in.figaroID != id {
		in.mu.Unlock()
		return false
	}
	in.cancelTranscriptSearchLocked()
	in.lt.tr.startJump(tg)
	in.lt.renderNow()
	in.mu.Unlock()
	in.pageTranscript()
	return true
}

func ariaWasReaped(ctx context.Context, ep sdk.Addr) (bool, error) {
	conn, err := sdk.DialAria(ep, nil)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	resp, err := conn.Form(ctx)
	if err != nil {
		return false, err
	}
	return form.RuntimeHas(resp.Snapshot, form.ReapedKey), nil
}
