package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/tool"
	"github.com/jack-work/figaro/sdk"
)

type oneToolProvider struct {
	tool  string
	calls atomic.Int32
}

func (p *oneToolProvider) Name() string        { return "mock" }
func (p *oneToolProvider) Fingerprint() string { return "mock/v0" }
func (p *oneToolProvider) SetModel(string)     {}
func (p *oneToolProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}

func (p *oneToolProvider) Send(_ context.Context, _ provider.SendInput, bus provider.Bus) error {
	msg := message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent("finished")}, StopReason: message.StopEnd}
	if p.calls.Add(1) == 1 {
		call := message.Content{Type: message.ContentToolInvoke, ToolCallID: "tc_endpoint", ToolName: p.tool, Arguments: map[string]any{}}
		bus.PushToolReady(call)
		msg = message.Message{Role: message.RoleOutput, Content: []message.Content{call}, StopReason: message.StopToolInvoke}
	}
	bus.PushMessageEnd(string(msg.StopReason))
	bus.PushFigaro(msg)
	return nil
}

type gatedTool struct {
	name    string
	started chan struct{}
	release chan struct{}
	run     func() string
}

func (g *gatedTool) Name() string        { return g.name }
func (g *gatedTool) Description() string { return "waits for the test, then runs" }
func (g *gatedTool) Parameters() any     { return map[string]any{} }
func (g *gatedTool) Execute(ctx context.Context, _ map[string]any, _ tool.OnOutput) ([]message.Content, error) {
	close(g.started)
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []message.Content{message.TextContent(g.run())}, nil
}

type drainRig struct {
	a       *Angelus
	hs      *Handlers
	dir     string
	live    string
	dormant string
	gate    *gatedTool
	stopped chan struct{}
}

func newDrainRig(t *testing.T, run func(r *drainRig) string) *drainRig {
	t.Helper()
	dir := t.TempDir()
	backend, err := store.NewXwalBackend(filepath.Join(dir, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	outfit, err := backend.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"system.model": json.RawMessage(`"m"`), "system.provider": json.RawMessage(`"mock"`),
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	r := &drainRig{dir: dir, stopped: make(chan struct{})}
	if r.live, err = backend.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	if r.dormant, err = backend.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	runtimeDir, err := os.MkdirTemp("", "drain")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	r.a = New(Config{RuntimeDir: runtimeDir, Backend: backend, SpoolDir: filepath.Join(dir, "spool")})
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := r.a.ServingContext(context.Background())
	r.hs = NewHandlers(ServerConfig{Angelus: r.a, Config: loaded, Ctx: ctx,
		ProviderFactory: func(string, provider.Knobs) (provider.Provider, error) { return &oneToolProvider{}, nil }})
	r.a.Handlers = r.hs.Map
	go r.a.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("unix", r.a.SocketPath)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the endpoint never opened: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	r.gate = &gatedTool{name: "endpoint", started: make(chan struct{}), release: make(chan struct{}), run: func() string { return run(r) }}
	reg := tool.NewRegistry()
	if err := reg.Register(r.gate); err != nil {
		t.Fatal(err)
	}
	agent := figaro.NewAgent(figaro.Config{ID: r.live, Provider: &oneToolProvider{tool: "endpoint"}, Backend: backend, Tools: reg, Spool: r.a.Spool})
	if err := r.a.Registry.Register(agent); err != nil {
		t.Fatal(err)
	}
	agent.OnTeardown(r.hs.h.bindAgentToHub(r.live, agent))
	agent.Redeliver()
	agent.SubmitPrompt(rpc.QuaRequest{Text: "use the endpoint"})
	select {
	case <-r.gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the tool never started")
	}
	deadline = time.Now().Add(5 * time.Second)
	for !asksForTool(agent.Context()) {
		if time.Now().After(deadline) {
			t.Fatal("the assistant message asking for the tool was never logged")
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Cleanup(func() {
		select {
		case <-r.gate.release:
		default:
			close(r.gate.release)
		}
		<-r.stopped
	})
	return r
}

func asksForTool(msgs []message.Message) bool {
	for _, m := range msgs {
		for _, c := range m.Content {
			if m.Role == message.RoleOutput && c.Type == message.ContentToolInvoke {
				return true
			}
		}
	}
	return false
}

func (r *drainRig) stop(t *testing.T, budget time.Duration) {
	t.Helper()
	go func() { r.a.Shutdown(budget); close(r.stopped) }()
	deadline := time.Now().Add(5 * time.Second)
	for !r.a.draining() {
		if time.Now().After(deadline) {
			t.Fatal("the stop never began draining")
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *drainRig) awaitStopped(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-r.stopped:
	case <-time.After(within):
		t.Fatalf("Shutdown did not return within %v", within)
	}
}

func (r *drainRig) reopen(t *testing.T) *store.XwalBackend {
	t.Helper()
	b, err := store.NewXwalBackend(filepath.Join(r.dir, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func toolResult(t *testing.T, b *store.XwalBackend, aria, id string) message.Content {
	t.Helper()
	ir, err := b.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ir.Read() {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == id {
				return c
			}
		}
	}
	t.Fatalf("no result for %s in %s's log", id, aria)
	return message.Content{}
}

// r3 section 2: a tool call running when the stop arrives finishes, and it can
// still reach the daemon while it runs: set on its own aria, show its form,
// and a forgotten send to a dormant aria, which waits in that aria's spool.
// The endpoint closes only once the drain is over.
func TestADrainServesSetShowAndSendFromARunningTool(t *testing.T) {
	var setErr, showErr, quaErr error
	var shown *rpc.FormResponse
	r := newDrainRig(t, nil)
	r.gate.run = func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		endpoint := transport.UnixEndpoint(r.a.SocketPath)
		self, err := sdk.DialAria(sdk.Addr{Endpoint: endpoint, ID: r.live}, func(string, json.RawMessage) {})
		if err != nil {
			setErr = err
			return "no endpoint"
		}
		defer self.Close()
		mantra, _ := json.Marshal("drained, not dropped")
		_, setErr = self.Set(ctx, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": mantra}, nil), 0)
		shown, showErr = self.Form(ctx)
		other, err := sdk.DialAria(sdk.Addr{Endpoint: endpoint, ID: r.dormant}, func(string, json.RawMessage) {})
		if err != nil {
			quaErr = err
			return "no endpoint"
		}
		defer other.Close()
		_, quaErr = other.QuaAnswer(ctx, rpc.QuaRequest{Text: "for after the restart"})
		return "done"
	}

	r.stop(t, 10*time.Second)
	close(r.gate.release)
	r.awaitStopped(t, 10*time.Second)

	if setErr != nil || showErr != nil || quaErr != nil {
		t.Fatalf("a call from the running tool was refused: set %v, show %v, send %v", setErr, showErr, quaErr)
	}
	if shown == nil {
		t.Fatal("show returned no form")
	}
	if c, err := net.Dial("unix", r.a.SocketPath); err == nil {
		c.Close()
		t.Fatal("the endpoint still accepts after the stop returned")
	}
	b := r.reopen(t)
	snap, err := b.FormState(r.live)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("mantra"); v == nil || *v != "drained, not dropped" {
		t.Fatalf("the set from the running tool did not land: %v", v)
	}
	if got := toolResult(t, b, r.live, "tc_endpoint"); got.IsError || got.Text != "done" {
		t.Fatalf("the drained tool's result is %q (error %v), want its own \"done\"", got.Text, got.IsError)
	}
	spooled, err := os.ReadFile(filepath.Join(r.dir, "spool", r.dormant+".json"))
	if err != nil {
		t.Fatalf("the send to the dormant aria is not in its spool: %v", err)
	}
	if !strings.Contains(string(spooled), "for after the restart") {
		t.Fatalf("the dormant aria's spool does not hold the send: %s", spooled)
	}
}

// A second stop does not wait out the budget: the running tool is cut, its
// result says so, and the stop goes on to the seal.
func TestASecondStopCutsTheDrain(t *testing.T) {
	r := newDrainRig(t, func(*drainRig) string { return "done" })
	r.stop(t, time.Minute)
	time.Sleep(100 * time.Millisecond)
	select {
	case <-r.stopped:
		t.Fatal("the drain did not wait for the running tool")
	default:
	}

	r.a.CutDrain()
	r.awaitStopped(t, cutGrace+killSlack+shutdownJoinBound)

	got := toolResult(t, r.reopen(t), r.live, "tc_endpoint")
	if !got.IsError || !strings.Contains(got.Text, "interrupted") {
		t.Fatalf("the cut tool's result is %q, want the interrupted notice", got.Text)
	}
}

// The drain refuses only the calls that start work the stop would then wait
// on. Everything else, from a tool still running, is served until the seal.
func TestTheDrainRefusesOnlyGCApplyAndMove(t *testing.T) {
	a := New(Config{RuntimeDir: t.TempDir(), Backend: store.NewTestBackend(t)})
	served := func(context.Context, json.RawMessage) (any, error) { return "served", nil }
	call := func(method string) error {
		_, err := a.refusingWhenStopping(method, served)(context.Background(), nil)
		return err
	}
	a.Registry.SetDraining()
	for _, m := range []string{rpc.MethodGCApply, rpc.MethodMove} {
		if err := call(m); !errors.Is(err, errStopping) {
			t.Errorf("%s during the drain: %v, want the stop's refusal", m, err)
		}
	}
	for _, m := range []string{rpc.MethodSet, rpc.MethodForm, rpc.MethodQua, rpc.MethodList, rpc.MethodStatus} {
		if err := call(m); err != nil {
			t.Errorf("%s during the drain was refused: %v", m, err)
		}
	}
	a.inflight.seal()
	if err := call(rpc.MethodSet); !errors.Is(err, errStopping) {
		t.Errorf("set after the seal: %v, want the stop's refusal", err)
	}
}

// Successions pause from the first signal, not from the seal.
func TestTheStopIsUnderWayFromTheDrain(t *testing.T) {
	a := New(Config{RuntimeDir: t.TempDir(), Backend: store.NewTestBackend(t)})
	if a.stopping() {
		t.Fatal("canary: a fresh daemon reports a stop")
	}
	a.Registry.SetDraining()
	if !a.stopping() {
		t.Fatal("a draining daemon does not report the stop, so successions run on")
	}
}

// The stop's own deadline covers every bounded stage it runs, so it never
// fires on a stop that is keeping its bounds.
func TestTheStopBoundCoversEveryStage(t *testing.T) {
	stages := DrainBudget + cutGrace + killSlack + shutdownJoinBound
	if got := StopBound(DrainBudget); got <= stages {
		t.Fatalf("StopBound %v leaves nothing for the store's close after %v of stages", got, stages)
	}
	if got := StopBound(DrainBudget); got >= 80*time.Second {
		t.Fatalf("StopBound %v reaches the units' TimeoutStopSec of 80s", got)
	}
}

// An aria idle or due while the daemon drains is not reclaimed or removed by
// the sweeps: the next daemon decides, with the drain behind it.
func TestTheEvictionSweepsHoldOffWhileDraining(t *testing.T) {
	a, _, removed := ttlSweepFixture(t, "due")
	one := 1
	a.Settings.Config.Memory.MaxLiveArias = &one
	old := time.Now().Add(-2 * defaultDormantAfter)
	idle := &wokenFigaro{id: "idle", lastActive: old, since: old}
	other := &wokenFigaro{id: "other", lastActive: old, since: old}
	for _, f := range []*wokenFigaro{idle, other} {
		if err := a.Registry.Register(f); err != nil {
			t.Fatal(err)
		}
	}
	a.Registry.SetDraining()

	sweepNow(a)
	a.hibernateIdleArias()
	a.capLiveArias()

	if len(*removed) != 0 {
		t.Errorf("the TTL sweep removed %v during the drain", *removed)
	}
	if idle.killed+other.killed != 0 {
		t.Errorf("a sweep reclaimed a live aria during the drain")
	}
}

// carry 2: a succession step that reaches a dormant aria during the drain
// (the failure page, the failure mark) lands in its spool and its form rather
// than failing with "the daemon is stopping".
// A send to a log must answer with the entry's turn and place, which only an
// append can give: during the drain it is refused with "send again".
