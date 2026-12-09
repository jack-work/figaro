package cli

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/sdk"
)

type visitProbe struct {
	mu       sync.Mutex
	log      []string
	notes    []string
	reaped   map[string]bool
	unknown  map[string]bool
	onScreen string
	gate     map[string]chan struct{}
	switches atomic.Uint64
}

func (p *visitProbe) record(s string) {
	p.mu.Lock()
	p.log = append(p.log, s)
	p.mu.Unlock()
}

func (p *visitProbe) visitor() *visitor {
	return &visitor{
		screen: p.switches.Load,
		resolve: func(_ context.Context, spec string) (string, sdk.Addr, error) {
			p.record("resolve " + spec)
			if p.unknown[spec] {
				return "", sdk.Addr{}, errors.New("no such aria: " + spec)
			}
			return spec, sdk.Addr{ID: spec}, nil
		},
		reaped: func(_ context.Context, ep sdk.Addr) (bool, error) {
			return p.reaped[ep.ID], nil
		},
		attend: func(_ context.Context, id string) (string, error) {
			if g := p.gate[id]; g != nil {
				<-g
			}
			p.record("attend " + id)
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.onScreen == id {
				return "attending " + id + " (already showing)", nil
			}
			p.onScreen = id
			p.switches.Add(1)
			return "attending " + id, nil
		},
		land: func(id string, tg jumpTarget) bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.log = append(p.log, "land "+id+" "+tg.String())
			return p.onScreen == id
		},
		openPath: func(text string) { p.record("open " + text) },
		note: func(msg string, err error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if err != nil {
				msg = "error: " + err.Error()
			}
			p.notes = append(p.notes, msg)
		},
	}
}

func (p *visitProbe) said() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.notes, " | ")
}

func (p *visitProbe) did() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.log, "; ")
}

func at(turn int) *jumpTarget { return &jumpTarget{turn: turn} }

func TestVisit_AttendsThenLands(t *testing.T) {
	p := &visitProbe{}
	v := p.visitor()
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "bbbbbbbb", at: at(3)})
	if got := p.did(); got != "resolve bbbbbbbb; attend bbbbbbbb; land bbbbbbbb turn 3" {
		t.Fatalf("did %q", got)
	}
}

func TestVisit_TheAriaOnScreenJumpsInPlace(t *testing.T) {
	p := &visitProbe{onScreen: "aaaaaaaa"}
	v := p.visitor()
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "aaaaaaaa", at: at(1)})
	if got := p.did(); !strings.HasSuffix(got, "land aaaaaaaa turn 1") || !strings.Contains(p.said(), "already showing") {
		t.Fatalf("did %q, said %q", got, p.said())
	}
}

func TestVisit_ReapedIsRefusedBareOrAtATurn(t *testing.T) {
	for _, a := range []ariaVisit{{spec: "cccccccc", at: at(2)}, {spec: "cccccccc", orPath: "cccccccc"}} {
		p := &visitProbe{reaped: map[string]bool{"cccccccc": true}}
		v := p.visitor()
		v.visit(context.Background(), v.ask(), a)
		if strings.Contains(p.did(), "attend") || strings.Contains(p.did(), "open") || !strings.Contains(p.said(), "was reaped") {
			t.Fatalf("%+v: did %q, said %q", a, p.did(), p.said())
		}
	}
}

func TestVisit_AnUnresolvedLookalikeOpensAsAPath(t *testing.T) {
	for _, text := range []string{"12345:7", "deadb:3", "@alice:5", "src/abcde:12", "4f3bf1df4:12", "foo-bar:3"} {
		id, tg, why, ok := ariaTurnRef(text)
		if !ok || why != "" {
			t.Fatalf("%q no longer parses as a ref; this test needs one that does", text)
		}
		p := &visitProbe{unknown: map[string]bool{id: true}}
		v := p.visitor()
		v.visit(context.Background(), v.ask(), ariaVisit{spec: id, at: &tg, orPath: text})
		if got := p.did(); got != "resolve "+id+"; open "+text || p.said() != "" {
			t.Fatalf("%q: did %q, said %q", text, got, p.said())
		}
	}
}

func TestVisit_AnUnknownIdWithNoPathSaysSo(t *testing.T) {
	p := &visitProbe{unknown: map[string]bool{"dddddddd": true}}
	v := p.visitor()
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "dddddddd", at: at(2)})
	if !strings.Contains(p.said(), "no such aria") || strings.Contains(p.did(), "open") {
		t.Fatalf("did %q, said %q", p.did(), p.said())
	}
}

func TestVisit_AnotherFigaroOnScreenIsSaidNotJumped(t *testing.T) {
	p := &visitProbe{}
	v := p.visitor()
	v.attend = func(context.Context, string) (string, error) { return "attending bbbbbbbb", nil }
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "bbbbbbbb", at: at(3)})
	if !strings.Contains(p.said(), "another figaro took the screen") {
		t.Fatalf("said %q", p.said())
	}
}

// Two asks of one aria at different turns: the last asked wins, whatever
// order the work finishes in.
func TestVisit_TheLastAskedWins(t *testing.T) {
	gate := make(chan struct{})
	p := &visitProbe{gate: map[string]chan struct{}{"bbbbbbbb": gate}}
	v := p.visitor()
	first, second := v.ask(), v.ask()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); v.visit(context.Background(), first, ariaVisit{spec: "bbbbbbbb", at: at(3)}) }()
	time.Sleep(20 * time.Millisecond)
	go func() { defer wg.Done(); v.visit(context.Background(), second, ariaVisit{spec: "bbbbbbbb", at: at(9)}) }()
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	got := p.did()
	if strings.Contains(got, "turn 3") || !strings.HasSuffix(got, "land bbbbbbbb turn 9") {
		t.Fatalf("did %q, want only turn 9 landed", got)
	}
}

// X:5 asked, then Y, while X's attend is still out: the late X must not
// jump, and Y must end on screen.
func TestVisit_ALateRequestDoesNotJumpOverANewerOne(t *testing.T) {
	gate := make(chan struct{})
	p := &visitProbe{gate: map[string]chan struct{}{"xxxxxxxx": gate}}
	v := p.visitor()
	first := v.ask()
	done := make(chan struct{})
	go func() { v.visit(context.Background(), first, ariaVisit{spec: "xxxxxxxx", at: at(5)}); close(done) }()
	time.Sleep(20 * time.Millisecond)
	second := v.ask()
	close(gate)
	<-done
	v.visit(context.Background(), second, ariaVisit{spec: "yyyyyyyy", at: at(2)})
	got := p.did()
	if strings.Contains(got, "land xxxxxxxx") || !strings.HasSuffix(got, "land yyyyyyyy turn 2") || p.onScreen != "yyyyyyyy" {
		t.Fatalf("did %q, on screen %q", got, p.onScreen)
	}
}

// A subject change made elsewhere (:attend, a hop) after the ask drops it.
func TestVisit_AScreenChangeAfterTheAskDropsIt(t *testing.T) {
	p := &visitProbe{}
	v := p.visitor()
	var screen atomic.Uint64
	v.screen = screen.Load
	n := v.ask()
	screen.Add(1)
	v.visit(context.Background(), n, ariaVisit{spec: "bbbbbbbb", at: at(3)})
	if got := p.did(); got != "" {
		t.Fatalf("a request older than the screen ran: %q", got)
	}
}

// A request superseded before it ran does nothing: it does not flash its
// aria onto the screen on the way to the newer one.
func TestVisit_ASupersededRequestDoesNotAttend(t *testing.T) {
	p := &visitProbe{}
	v := p.visitor()
	first, second := v.ask(), v.ask()
	v.visit(context.Background(), first, ariaVisit{spec: "xxxxxxxx", at: at(5)})
	v.visit(context.Background(), second, ariaVisit{spec: "yyyyyyyy", at: at(2)})
	if got := p.did(); strings.Contains(got, "xxxxxxxx") {
		t.Fatalf("the superseded request ran: %q", got)
	}
}
