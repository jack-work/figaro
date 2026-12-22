package angelus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/sandbox/local"
)

type roundsProvider struct {
	rounds []string
	turns  chan []string
}

func (*roundsProvider) Name() string        { return "mock" }
func (*roundsProvider) Fingerprint() string { return "rounds/v1" }
func (*roundsProvider) SetModel(string)     {}
func (*roundsProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}

func (p *roundsProvider) Send(_ context.Context, in provider.SendInput, bus provider.Bus) error {
	var results []string
	for _, e := range in.FigLog.Read() {
		var got []string
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult {
				got = append(got, strings.TrimSpace(c.Text))
			}
		}
		if e.Payload.Role == message.RoleInput && len(got) == 0 {
			results = results[:0]
		}
		results = append(results, got...)
	}
	var msg message.Message
	if n := len(results); n < len(p.rounds) {
		args := map[string]interface{}{"command": p.rounds[n]}
		if cmd, bg := strings.CutPrefix(p.rounds[n], "bg:"); bg {
			args = map[string]interface{}{"command": cmd, "background": true}
		}
		call := message.Content{Type: message.ContentToolInvoke, ToolCallID: fmt.Sprintf("c%d-%d", time.Now().UnixNano(), n), ToolName: "bash",
			Arguments: args}
		bus.PushToolInvokeStart(call.ToolCallID, call.ToolName)
		bus.PushToolReady(call)
		msg = message.Message{Role: message.RoleOutput, Content: []message.Content{call}, StopReason: message.StopToolInvoke}
	} else {
		msg = message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent("done")}, StopReason: message.StopEnd}
		out := append([]string(nil), results...)
		defer func() { p.turns <- out }()
	}
	bus.PushMessageEnd(string(msg.StopReason))
	bus.PushFigaro(msg)
	return nil
}

type twoBoxes struct {
	grantRig
	judge, alpha servedBox
	p            *roundsProvider
}

func twoBoxRig(t *testing.T, rounds ...string) twoBoxes {
	t.Helper()
	judge, alpha := serveBox(t), serveBox(t)
	p := &roundsProvider{rounds: rounds, turns: make(chan []string, 4)}
	cfg := fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n[sandbox.boxes.alpha]\nexec = %q\n", judge.sock, alpha.sock)
	r := newRigProviding(t, grantPolicy, cfg, func(string, provider.Knobs) (provider.Provider, error) { return p, nil }, thatWakesFigaros)
	return twoBoxes{grantRig: r, judge: judge, alpha: alpha, p: p}
}

func (b twoBoxes) turn(t *testing.T, id string) []string {
	t.Helper()
	if _, err := b.h[rpc.MethodQua](asOwner(), withAria(t, id, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-b.p.turns:
		return out
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not finish")
		return nil
	}
}

func (b twoBoxes) move(t *testing.T, id string, to any) {
	t.Helper()
	req := rpc.SetRequest{Patch: unsetPatch("system.sandbox")}
	if to != nil {
		req = rpc.SetRequest{Patch: *heldPatch(t, map[string]any{"system.sandbox": to})}
	}
	if _, err := b.h[rpc.MethodSet](asOwner(), withAria(t, id, req)); err != nil {
		t.Fatal(err)
	}
}

func ranIn(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("tool results %q, want %d", got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("round %d ran in %q, want %q (all: %q)", i, got[i], want[i], got)
		}
	}
}

func TestMovingALiveAriaToAnotherBoxMovesItsNextToolCall(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	moved, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	stays, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, moved.FigaroID), b.judge.ws)
	ranIn(t, b.turn(t, stays.FigaroID), b.judge.ws)

	b.move(t, moved.FigaroID, "alpha")
	ranIn(t, b.turn(t, moved.FigaroID), b.alpha.ws)
	ranIn(t, b.turn(t, stays.FigaroID), b.judge.ws)
}

func TestUnsettingALiveAriasBoxRunsItsToolsOnTheHostAsConfigured(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	b.move(t, id.FigaroID, nil)
	host, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, id.FigaroID), host)
}

func TestAMoveDuringARunningToolLetsItFinishAndMovesTheNextRound(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	started := gate + ".started"
	b := twoBoxRig(t, fmt.Sprintf("touch %q; while [ ! -e %q ]; do sleep 0.02; done; pwd", started, gate), "pwd")
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.h[rpc.MethodQua](asOwner(), withAria(t, id.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first tool never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.move(t, id.FigaroID, "alpha")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-b.p.turns:
		ranIn(t, out, b.judge.ws, b.alpha.ws)
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not finish")
	}
}

type turnEnds chan string

func (c turnEnds) Notify(method string, params any) error {
	if method == rpc.MethodTurnDone {
		if d, ok := params.(rpc.DoneEntry); ok {
			c <- d.Reason
		}
	}
	return nil
}

func TestMovingALiveAriaIntoABoxThatRefusesItsProviderStopsItsTurns(t *testing.T) {
	judge, alpha := serveBox(t), serveBox(t)
	p := &roundsProvider{rounds: []string{"pwd"}, turns: make(chan []string, 4)}
	cfg := fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n[sandbox.boxes.alpha]\nexec = %q\nproviders = [\"other\"]\n", judge.sock, alpha.sock)
	r := newRigProviding(t, grantPolicy, cfg, func(string, provider.Knobs) (provider.Provider, error) { return p, nil })
	b := twoBoxes{grantRig: r, judge: judge, alpha: alpha, p: p}
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	hear := func() (turnEnds, func()) {
		live, ok := r.a.Registry.Get(id.FigaroID).(*figaro.Agent)
		if !ok {
			t.Fatal("the aria is not resident")
		}
		ends := make(turnEnds, 4)
		return ends, live.Subscribe(ends)
	}
	first, unhear := hear()
	ranIn(t, b.turn(t, id.FigaroID), judge.ws)
	select {
	case <-first:
	case <-time.After(15 * time.Second):
		t.Fatal("the first turn did not end")
	}
	unhear()
	b.move(t, id.FigaroID, "alpha")

	ends, unhear := hear()
	defer unhear()
	if _, err := r.h[rpc.MethodQua](asOwner(), withAria(t, id.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	select {
	case reason := <-ends:
		if !strings.Contains(reason, "does not allow provider") {
			t.Fatalf("turn in a box that refuses its provider ended %q", reason)
		}
	case out := <-p.turns:
		t.Fatalf("the refused provider ran a turn: %q", out)
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not finish")
	}
}

type midRoundProvider struct {
	started, moved string
	turns          chan []string
}

func (*midRoundProvider) Name() string        { return "mock" }
func (*midRoundProvider) Fingerprint() string { return "midround/v1" }
func (*midRoundProvider) SetModel(string)     {}
func (*midRoundProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}

func (p *midRoundProvider) Send(ctx context.Context, in provider.SendInput, bus provider.Bus) error {
	var results []string
	for _, e := range in.FigLog.Read() {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult {
				results = append(results, strings.TrimSpace(c.Text))
			}
		}
	}
	if len(results) > 0 {
		msg := message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent("done")}, StopReason: message.StopEnd}
		defer func() { p.turns <- results }()
		bus.PushMessageEnd(string(msg.StopReason))
		bus.PushFigaro(msg)
		return nil
	}
	first := message.Content{Type: message.ContentToolInvoke, ToolCallID: "first", ToolName: "bash",
		Arguments: map[string]interface{}{"command": fmt.Sprintf("touch %q; pwd", p.started)}}
	second := message.Content{Type: message.ContentToolInvoke, ToolCallID: "second", ToolName: "bash",
		Arguments: map[string]interface{}{"command": "pwd"}}
	bus.PushToolInvokeStart(first.ToolCallID, first.ToolName)
	bus.PushToolReady(first)
	for {
		if _, err := os.Stat(p.moved); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	bus.PushToolInvokeStart(second.ToolCallID, second.ToolName)
	bus.PushToolReady(second)
	msg := message.Message{Role: message.RoleOutput, Content: []message.Content{first, second}, StopReason: message.StopToolInvoke}
	bus.PushMessageEnd(string(msg.StopReason))
	bus.PushFigaro(msg)
	return nil
}

func TestAToolDispatchedAfterAMoveInTheSameRoundIsNotRunInTheOldBox(t *testing.T) {
	judge, alpha := serveBox(t), serveBox(t)
	dir := t.TempDir()
	p := &midRoundProvider{started: filepath.Join(dir, "started"), moved: filepath.Join(dir, "moved"), turns: make(chan []string, 4)}
	cfg := fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n[sandbox.boxes.alpha]\nexec = %q\n", judge.sock, alpha.sock)
	r := newRigProviding(t, grantPolicy, cfg, func(string, provider.Knobs) (provider.Provider, error) { return p, nil })
	b := twoBoxes{grantRig: r, judge: judge, alpha: alpha}
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.h[rpc.MethodQua](asOwner(), withAria(t, id.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, p.started)
	b.move(t, id.FigaroID, "alpha")
	if err := os.WriteFile(p.moved, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-p.turns:
		if len(out) != 2 || out[0] != judge.ws {
			t.Fatalf("tool results %q, want the first in %s", out, judge.ws)
		}
		if strings.Contains(out[1], judge.ws) || !strings.Contains(out[1], "system.sandbox changed") {
			t.Fatalf("the call dispatched after the move: %q", out[1])
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not finish")
	}
}

func waitFor(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func sessionRig(t *testing.T) (twoBoxes, string) {
	t.Helper()
	pids := filepath.Join(t.TempDir(), "pids")
	b := twoBoxRig(t, fmt.Sprintf("bg:echo $$ >> %q; exec sleep 300", pids))
	t.Cleanup(func() {
		for _, pid := range readPids(t, pids) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return b, pids
}

func readPids(t *testing.T, path string) []int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func (b twoBoxes) startSession(t *testing.T, id, pids string) int {
	t.Helper()
	before := len(readPids(t, pids))
	b.turn(t, id)
	deadline := time.Now().Add(10 * time.Second)
	for len(readPids(t, pids)) == before {
		if time.Now().After(deadline) {
			t.Fatal("the background session never wrote its pid")
		}
		time.Sleep(10 * time.Millisecond)
	}
	pid := readPids(t, pids)[before]
	if syscall.Kill(pid, 0) != nil {
		t.Fatalf("canary: session %d is not running", pid)
	}
	return pid
}

func pidGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err != nil || strings.Contains(string(raw), ") Z ") {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestMovingAHostAriaIntoABoxEndsItsHostSessions(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	host := b.startSession(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "judge")
	b.startSession(t, id.FigaroID, pids)
	if !pidGone(host, 5*time.Second) {
		t.Fatalf("host session %d outlived the move into a box", host)
	}
	eventually(t, 5*time.Second, "the host, which has no cgroup here, is marked as unconfirmed", func() bool {
		marker, ok := b.unreaped(t, id.FigaroID, "local")
		return ok && strings.Contains(marker, "did not confirm")
	})
}

func TestMovingABoxAriaToAnotherBoxEndsItsSessionsInTheOldOneAndKillEndsTheRest(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	inJudge := b.startSession(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "alpha")
	inAlpha := b.startSession(t, id.FigaroID, pids)
	if !pidGone(inJudge, 5*time.Second) {
		t.Fatalf("session %d in judge outlived the move to alpha", inJudge)
	}
	if _, err := b.call(asOwner(), rpc.MethodKill, rpc.KillRequest{FigaroID: id.FigaroID}); err != nil {
		t.Fatal(err)
	}
	if !pidGone(inAlpha, 5*time.Second) {
		t.Fatalf("session %d in alpha outlived the kill", inAlpha)
	}
}

func TestSettingLocalOnAHostAriaIsNoMove(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	host := b.startSession(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "local")
	b.startSession(t, id.FigaroID, pids)
	if pidGone(host, 500*time.Millisecond) {
		t.Fatalf("setting local on a host aria ended its host session %d", host)
	}
}

func (b twoBoxes) unreaped(t *testing.T, id, box string) (string, bool) {
	t.Helper()
	snap, err := b.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup(form.SandboxUnreapedOf(box)); v != nil {
		return *v, true
	}
	return "", false
}

func eventually(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %s: %s", within, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b twoBoxes) judgeAway(t *testing.T) func() {
	t.Helper()
	away := b.judge.sock + ".away"
	if err := os.Rename(b.judge.sock, away); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(away, b.judge.sock); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAMoveOutOfABoxThatIsDownKeepsItsScopeOnTheFormUntilAReapSucceeds(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	inJudge := b.startSession(t, id.FigaroID, pids)
	back := b.judgeAway(t)
	b.move(t, id.FigaroID, "alpha")
	b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "the scope left in judge is on the form", func() bool {
		marker, ok := b.unreaped(t, id.FigaroID, "judge")
		return ok && strings.Contains(marker, id.FigaroID) && strings.Contains(marker, "box judge")
	})
	if marker, _ := b.unreaped(t, id.FigaroID, "judge"); strings.Contains(marker, b.judge.sock) || strings.Contains(marker, "/") {
		t.Fatalf("the marker carries a raw box error: %q", marker)
	}
	if pidGone(inJudge, 200*time.Millisecond) {
		t.Fatal("canary: the session in judge ended while judge was unreachable")
	}
	if got := listedRow(t, b.grantRig, id.FigaroID).Unreaped; len(got) != 1 || got[0] != "judge" {
		t.Fatalf("the list row names %q as left with sessions, want judge", got)
	}
	back()
	b.startSession(t, id.FigaroID, pids)
	if !pidGone(inJudge, 10*time.Second) {
		t.Fatalf("session %d in judge outlived the retry once judge was back", inJudge)
	}
	eventually(t, 5*time.Second, "judge, which has no cgroup, is marked as ended but unconfirmed", func() bool {
		marker, ok := b.unreaped(t, id.FigaroID, "judge")
		return ok && strings.Contains(marker, "were ended") && strings.Contains(marker, "did not confirm")
	})
}

func TestKillEndsTheSessionsInABoxTheAriaCouldNotReapWhenItLeft(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	inJudge := b.startSession(t, id.FigaroID, pids)
	back := b.judgeAway(t)
	b.move(t, id.FigaroID, "alpha")
	b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "the scope left in judge is on the form", func() bool {
		_, ok := b.unreaped(t, id.FigaroID, "judge")
		return ok
	})
	back()
	if _, err := b.call(asOwner(), rpc.MethodKill, rpc.KillRequest{FigaroID: id.FigaroID}); err != nil {
		t.Fatal(err)
	}
	if !pidGone(inJudge, 5*time.Second) {
		t.Fatalf("session %d in judge outlived the kill", inJudge)
	}
}

func TestABoxThatHangsDoesNotHoldTheRoundThatLeavesIt(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	b.startSession(t, id.FigaroID, pids)
	b.judgeAway(t)
	hung, err := net.Listen("unix", b.judge.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hung.Close() })
	go func() {
		for {
			c, err := hung.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	b.move(t, id.FigaroID, "alpha")
	start := time.Now()
	b.startSession(t, id.FigaroID, pids)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the round that left a hung box took %s", took)
	}
	if _, ok := b.unreaped(t, id.FigaroID, "judge"); !ok {
		t.Fatal("the hung box was not kept on the form to retry")
	}
}

func TestMovingAHostAriaIntoABoxDropsItsHostCwd(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := b.backend.FormState(id.FigaroID)
	if err != nil {
		t.Fatal(err)
	}
	cwd := snap.Lookup("system.cwd")
	if cwd == nil || *cwd == "" {
		t.Fatal("canary: a host aria has no system.cwd to drop")
	}
	b.move(t, id.FigaroID, "judge")
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	snap, err = b.backend.FormState(id.FigaroID)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("system.cwd"); v != nil {
		t.Fatalf("system.cwd %q survived the move into a box", *v)
	}
}

func (b twoBoxes) away(t *testing.T, sock string) func() {
	t.Helper()
	if err := os.Rename(sock, sock+".away"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(sock+".away", sock); err != nil {
			t.Fatal(err)
		}
	}
}

func (b twoBoxes) kill(t *testing.T, id string) {
	t.Helper()
	if _, err := b.call(asOwner(), rpc.MethodKill, rpc.KillRequest{FigaroID: id}); err != nil {
		t.Fatal(err)
	}
}

func TestKillEndsTheSessionsInTheBoxTheToolsAreBoundTo(t *testing.T) {
	for name, leave := range map[string]func(b twoBoxes, id string){
		"moved, no turn since": func(b twoBoxes, id string) { b.move(t, id, "alpha") },
		"unset, no turn since": func(b twoBoxes, id string) { b.move(t, id, nil) },
		"moved into a box that is down": func(b twoBoxes, id string) {
			b.away(t, b.alpha.sock)
			b.move(t, id, "alpha")
			if _, err := b.h[rpc.MethodQua](asOwner(), withAria(t, id, rpc.QuaRequest{Text: "go"})); err != nil {
				t.Fatal(err)
			}
			eventually(t, 10*time.Second, "the round into the down box ends", func() bool {
				snap, _ := b.backend.FormState(id)
				return form.RuntimeHas(snap, form.FailureReasonKey)
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, pids := sessionRig(t)
			id, err := b.create(asOwner(), "judged")
			if err != nil {
				t.Fatal(err)
			}
			inJudge := b.startSession(t, id.FigaroID, pids)
			leave(b, id.FigaroID)
			b.kill(t, id.FigaroID)
			if !pidGone(inJudge, 5*time.Second) {
				t.Fatalf("session %d in judge, where the tools were bound, outlived the kill", inJudge)
			}
		})
	}
}

func TestAnAriaMovedWhileAsleepEndsItsSessionsInTheOldBoxWhenItWakes(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	inJudge := b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "the aria hibernates", func() bool {
		return b.a.Registry.Hibernate(id.FigaroID) == nil
	})
	if b.a.Registry.Get(id.FigaroID) != nil {
		t.Fatal("canary: the aria is still resident")
	}
	if pidGone(inJudge, 200*time.Millisecond) {
		t.Fatal("canary: hibernation ended the aria's session")
	}
	b.move(t, id.FigaroID, "alpha")
	inAlpha := b.startSession(t, id.FigaroID, pids)
	if !pidGone(inJudge, 10*time.Second) {
		t.Fatalf("session %d in judge outlived a wake into alpha", inJudge)
	}
	b.kill(t, id.FigaroID)
	if !pidGone(inAlpha, 5*time.Second) {
		t.Fatalf("session %d in alpha outlived the kill", inAlpha)
	}
}

func TestAForkInheritsNoBoxItsParentLeftOrWasBoundTo(t *testing.T) {
	b, pids := sessionRig(t)
	parent, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	b.startSession(t, parent.FigaroID, pids)
	b.away(t, b.judge.sock)
	b.move(t, parent.FigaroID, "alpha")
	b.startSession(t, parent.FigaroID, pids)
	eventually(t, 5*time.Second, "the parent lists judge", func() bool {
		_, ok := b.unreaped(t, parent.FigaroID, "judge")
		return ok
	})
	out, err := b.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent.FigaroID})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := b.backend.FormState(out.(rpc.ForkResponse).Alternative)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{form.SandboxBoundKey, form.SandboxUnreapedOf("judge")} {
		if snap.Has(k) {
			t.Errorf("the fork inherited %s", k)
		}
	}
}

func TestAMoveIntoABoxThatCannotOpenKeepsTheHostCwd(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if v := b.cwdOf(t, id.FigaroID); v == "" {
		t.Fatal("canary: a host aria has no system.cwd")
	}
	b.away(t, b.judge.sock)
	b.move(t, id.FigaroID, "judge")
	if _, err := b.h[rpc.MethodQua](asOwner(), withAria(t, id.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "the round into the down box ends", func() bool {
		snap, _ := b.backend.FormState(id.FigaroID)
		return form.RuntimeHas(snap, form.FailureReasonKey)
	})
	if v := b.cwdOf(t, id.FigaroID); v == "" {
		t.Fatal("a move into a box that could not open dropped the aria's cwd")
	}
}

func TestAHostAriaMovedIntoABoxWhileAsleepWakesInTheBoxWorkspace(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	host := b.turn(t, id.FigaroID)
	eventually(t, 5*time.Second, "the aria hibernates", func() bool {
		return b.a.Registry.Hibernate(id.FigaroID) == nil
	})
	b.move(t, id.FigaroID, "judge")
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	if v := b.cwdOf(t, id.FigaroID); v != "" {
		t.Fatalf("system.cwd %q (the host dir %q) survived a wake into a box", v, host)
	}
}

func TestABoxRemovedByAReloadRefusesTheRoundAndRunsNothingOnTheHost(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	b.dropJudge(t)
	if _, err := b.h[rpc.MethodQua](asOwner(), withAria(t, id.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "the round in a removed box is refused", func() bool {
		snap, _ := b.backend.FormState(id.FigaroID)
		reason := form.RuntimeLookup(snap, form.FailureReasonKey)
		return reason != nil && strings.Contains(*reason, "no longer configured")
	})
	select {
	case out := <-b.p.turns:
		t.Fatalf("a tool ran after its box was removed: %q", out)
	default:
	}
}

func (b twoBoxes) cwdOf(t *testing.T, id string) string {
	t.Helper()
	snap, err := b.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("system.cwd"); v != nil {
		return *v
	}
	return ""
}

func TestABoxRemovedByAReloadStaysListedAsLeftNotReapedAsTheHost(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	b.startSession(t, id.FigaroID, pids)
	b.away(t, b.judge.sock)
	b.move(t, id.FigaroID, "alpha")
	b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "judge is listed", func() bool {
		_, ok := b.unreaped(t, id.FigaroID, "judge")
		return ok
	})
	b.dropJudge(t)
	b.startSession(t, id.FigaroID, pids)
	time.Sleep(500 * time.Millisecond)
	if _, ok := b.unreaped(t, id.FigaroID, "judge"); !ok {
		t.Fatal("a box removed from the config was cleared as if its sessions had ended")
	}
}

func (b twoBoxes) dropJudge(t *testing.T) {
	t.Helper()
	cfgPath := filepath.Join(filepath.Dir(b.policy), "config.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	without := strings.Replace(string(raw), fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n", b.judge.sock), "", 1)
	if without == string(raw) {
		t.Fatal("canary: the config names no judge box to remove")
	}
	if err := os.WriteFile(cfgPath, []byte(without), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.h[rpc.MethodConfigure](asOwner(), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func (b twoBoxes) hang(t *testing.T, sock string) {
	t.Helper()
	b.away(t, sock)
	hung, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hung.Close() })
	go func() {
		for {
			c, err := hung.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
}

func TestAHungBoxDoesNotStarveTheKillOfAnotherBox(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	inJudge := b.startSession(t, id.FigaroID, pids)
	back := b.judgeAway(t)
	b.move(t, id.FigaroID, "alpha")
	b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "judge is listed", func() bool {
		_, ok := b.unreaped(t, id.FigaroID, "judge")
		return ok
	})
	back()
	b.hang(t, b.alpha.sock)
	b.kill(t, id.FigaroID)
	if !pidGone(inJudge, 2*time.Second) {
		t.Fatalf("session %d in judge outlived a kill whose other box hung", inJudge)
	}
	if marker, _ := b.unreaped(t, id.FigaroID, "judge"); strings.Contains(marker, "may still run in box judge, which it left") {
		t.Fatalf("judge is still listed as not reached after the kill reached it: %q", marker)
	}
}

func TestAWakeForgetsABoundBoxThisNodeDoesNotHave(t *testing.T) {
	b := twoBoxRig(t, "pwd")
	id, err := b.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	eventually(t, 5*time.Second, "the aria hibernates", func() bool {
		return b.a.Registry.Hibernate(id.FigaroID) == nil
	})
	elsewhere, _ := json.Marshal("elsewhere")
	if _, err := b.backend.ApplyFormPrivileged(id.FigaroID, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.SandboxBoundKey: elsewhere}, nil)); err != nil {
		t.Fatal(err)
	}
	ranIn(t, b.turn(t, id.FigaroID), b.judge.ws)
	if _, ok := b.unreaped(t, id.FigaroID, "elsewhere"); ok {
		t.Fatal("a box another node had is listed as left with sessions on this one")
	}
	snap, err := b.backend.FormState(id.FigaroID)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup(form.SandboxBoundKey); v == nil || *v != "judge" {
		t.Fatalf("bound box %v after the wake, want judge", v)
	}
}

func TestAnUnconfirmedBoxIsNotClearedByAHostThatRemembersNothing(t *testing.T) {
	b, pids := sessionRig(t)
	id, err := b.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	b.startSession(t, id.FigaroID, pids)
	b.move(t, id.FigaroID, "judge")
	b.startSession(t, id.FigaroID, pids)
	eventually(t, 5*time.Second, "the host is marked as unconfirmed", func() bool {
		marker, ok := b.unreaped(t, id.FigaroID, "local")
		return ok && strings.Contains(marker, "did not confirm")
	})
	eventually(t, 5*time.Second, "the aria hibernates", func() bool {
		return b.a.Registry.Hibernate(id.FigaroID) == nil
	})
	b.a.Sessions = local.NewHost(local.DefaultTTL)
	b.startSession(t, id.FigaroID, pids)
	time.Sleep(300 * time.Millisecond)
	if marker, ok := b.unreaped(t, id.FigaroID, "local"); !ok || !strings.Contains(marker, "did not confirm") {
		t.Fatalf("a restarted host that remembers nothing cleared the unconfirmed host: %q %v", marker, ok)
	}
}
