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
	entered  chan string
	switches atomic.Uint64
	locking  func()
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
			if p.entered != nil {
				p.entered <- id
			}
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
		fallback: func(f func(*transcript), still func() bool) {
			if p.locking != nil {
				p.locking()
			}
			if !still() {
				return
			}
			f(&transcript{openPath: func(text string) { p.record("open " + text) }})
		},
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

func probeVisits(t *testing.T, v *visitor) *visits {
	t.Helper()
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newVisits(life, v, func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) })
}

func waitVisits(t *testing.T, vs *visits) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !vs.q.Quiet() {
		if time.Now().After(deadline) {
			t.Fatal("the visitor never went quiet")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func entered(t *testing.T, p *visitProbe, want string) {
	t.Helper()
	select {
	case got := <-p.entered:
		if got != want {
			t.Fatalf("attend entered for %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("attend for %q never started", want)
	}
}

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
	for _, a := range []ariaVisit{{spec: "cccccccc", at: at(2)}, {spec: "cccccccc", orElse: openAsPath("cccccccc")}} {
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
		v.visit(context.Background(), v.ask(), ariaVisit{spec: id, at: &tg, orElse: openAsPath(text)})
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

// Two asks of one aria at different turns: the second arrives while the
// first is attending, and only the second lands.
func TestVisit_TheLastAskedWins(t *testing.T) {
	gate := make(chan struct{})
	p := &visitProbe{gate: map[string]chan struct{}{"bbbbbbbb": gate}, entered: make(chan string, 4)}
	vs := probeVisits(t, p.visitor())
	vs.ask(ariaVisit{spec: "bbbbbbbb", at: at(3)})
	entered(t, p, "bbbbbbbb")
	vs.ask(ariaVisit{spec: "bbbbbbbb", at: at(9)})
	close(gate)
	entered(t, p, "bbbbbbbb")
	waitVisits(t, vs)
	got := p.did()
	if strings.Contains(got, "turn 3") || !strings.HasSuffix(got, "land bbbbbbbb turn 9") {
		t.Fatalf("did %q, want only turn 9 landed", got)
	}
}

// X:5 asked, then Y, while X's attend is still out: the late X must not
// jump, and Y must end on screen.
func TestVisit_ALateRequestDoesNotJumpOverANewerOne(t *testing.T) {
	gate := make(chan struct{})
	p := &visitProbe{gate: map[string]chan struct{}{"xxxxxxxx": gate}, entered: make(chan string, 4)}
	vs := probeVisits(t, p.visitor())
	vs.ask(ariaVisit{spec: "xxxxxxxx", at: at(5)})
	entered(t, p, "xxxxxxxx")
	vs.ask(ariaVisit{spec: "yyyyyyyy", at: at(2)})
	close(gate)
	entered(t, p, "yyyyyyyy")
	waitVisits(t, vs)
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
	if !strings.Contains(p.said(), "another figaro came on screen first") {
		t.Fatalf("the dropped request was silent: %q", p.said())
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

// The attend a visit makes re-arms the pager's hooks. A request made after
// that, before the visit lands, must still be ordered after it: the hooks
// must not hand it to a fresh visitor that knows nothing of the first.
func TestVisit_ARequestAfterTheRetargetIsStillOrdered(t *testing.T) {
	var out countingWriter
	in, lt := navInput(t, &out, true)
	gate := make(chan struct{})
	p := &visitProbe{gate: map[string]chan struct{}{"xxxxxxxx": gate}, entered: make(chan string, 4)}
	v := p.visitor()
	attend := v.attend
	v.attend = func(ctx context.Context, id string) (string, error) {
		in.mu.Lock()
		in.wireHooks()
		in.mu.Unlock()
		return attend(ctx, id)
	}
	in.visits = probeVisits(t, v)
	in.mu.Lock()
	in.wireHooks()
	in.mu.Unlock()

	lt.tr.visit(ariaVisit{spec: "xxxxxxxx", at: at(5)})
	entered(t, p, "xxxxxxxx")
	in.mu.Lock()
	ask := lt.tr.visit
	in.mu.Unlock()
	ask(ariaVisit{spec: "yyyyyyyy", at: at(2)})
	close(gate)
	entered(t, p, "yyyyyyyy")
	waitVisits(t, in.visits)
	if got := p.did(); strings.Contains(got, "land xxxxxxxx") || !strings.HasSuffix(got, "land yyyyyyyy turn 2") {
		t.Fatalf("did %q", got)
	}
}

func TestVisit_AReapedCheckThatFailsRefuses(t *testing.T) {
	p := &visitProbe{}
	v := p.visitor()
	v.reaped = func(context.Context, sdk.Addr) (bool, error) { return false, errors.New("dial: connection refused") }
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "bbbbbbbb", at: at(3)})
	if strings.Contains(p.did(), "attend") || !strings.Contains(p.said(), "connection refused") {
		t.Fatalf("did %q, said %q", p.did(), p.said())
	}
}

func TestVisit_ANodeQualifiedRefIsResolvedCheckedAndAttendedWhole(t *testing.T) {
	const ref = "spain2/a5647bfbc216b8a09ffea9586393c289:4"
	id, tg, why, ok := ariaTurnRef(ref)
	if !ok || why != "" {
		t.Fatalf("%q did not parse: %q", ref, why)
	}
	p := &visitProbe{}
	v := p.visitor()
	var checked string
	v.reaped = func(_ context.Context, ep sdk.Addr) (bool, error) { checked = ep.ID; return false, nil }
	v.visit(context.Background(), v.ask(), ariaVisit{spec: id, at: &tg})
	whole := "spain2/a5647bfbc216b8a09ffea9586393c289"
	if checked != whole || p.did() != "resolve "+whole+"; attend "+whole+"; land "+whole+" turn 4" {
		t.Fatalf("checked %q, did %q", checked, p.did())
	}
}

// The screen changes while the ref is being resolved and nothing resolves:
// the fallback would act on another aria's transcript, so it does not run.
func TestVisit_TheFallbackIsScreenCheckedLikeTheLand(t *testing.T) {
	for _, newer := range []bool{false, true} {
		p := &visitProbe{unknown: map[string]bool{"12345": true}}
		v := p.visitor()
		var tk visitTicket
		resolve := v.resolve
		v.resolve = func(ctx context.Context, spec string) (string, sdk.Addr, error) {
			if newer {
				v.ask()
			} else {
				p.switches.Add(1)
			}
			return resolve(ctx, spec)
		}
		tk = v.ask()
		v.visit(context.Background(), tk, ariaVisit{spec: "12345", at: at(7), orElse: openAsPath("12345:7")})
		if strings.Contains(p.did(), "open") {
			t.Fatalf("newer=%v: the fallback ran after the screen moved on: %q", newer, p.did())
		}
	}
}

// The switch lands after the check before the fallback, while the fallback
// waits for the render lock: the check inside the lock catches it, and the
// note names what was dropped.
func TestVisit_TheFallbackRechecksInsideTheLock(t *testing.T) {
	p := &visitProbe{unknown: map[string]bool{"12345": true}}
	p.locking = func() { p.switches.Add(1) }
	v := p.visitor()
	v.visit(context.Background(), v.ask(), ariaVisit{spec: "12345", at: at(7), orElse: openAsPath("12345:7")})
	if strings.Contains(p.did(), "open") {
		t.Fatalf("the fallback ran on the new screen: %q", p.did())
	}
	if said := p.said(); !strings.Contains(said, "path open of 12345:7") || strings.Contains(said, "not attended") {
		t.Fatalf("the drop did not name the path open: %q", said)
	}
}

// The session's own fallback: the still check decides, under the render
// lock, whether the fallback touches the transcript at all.
func TestSessionFallback_RunsOnlyWhileStillCurrent(t *testing.T) {
	fixtures := []struct {
		name    string
		still   bool
		wantRan bool
	}{
		{name: "screen unchanged", still: true, wantRan: true},
		{name: "screen moved while waiting for the lock", still: false, wantRan: false},
	}
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			var out countingWriter
			in, lt := navInput(t, &out, true)
			var ran bool
			var onTranscript *transcript
			in.newVisitor().fallback(func(tr *transcript) { ran, onTranscript = true, tr }, func() bool { return f.still })
			if ran != f.wantRan || ran && onTranscript != lt.tr {
				t.Fatalf("ran %v on the session transcript %v, want ran %v", ran, onTranscript == lt.tr, f.wantRan)
			}
		})
	}
}
