package figaro_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/tool"
	"github.com/jack-work/figaro/internal/uiir"
)

func boxedTools(t *testing.T, box string, closed *atomic.Int32) (figaro.Toolbox, *namedTool) {
	t.Helper()
	bash := &namedTool{name: "bash"}
	reg := tool.NewRegistry()
	if err := reg.Register(bash); err != nil {
		t.Fatal(err)
	}
	return figaro.Toolbox{Box: box, Tools: reg, Close: func() { closed.Add(1) }}, bash
}

func runBoxed(t *testing.T, sandbox string, box figaro.Toolbox, in figaro.ToolboxFactory) (*forgingProvider, string, *figaro.Agent) {
	t.Helper()
	keys := map[string]json.RawMessage{
		"system.model":    json.RawMessage(`"mock"`),
		"system.provider": json.RawMessage(`"forging"`),
		"system.sandbox":  json.RawMessage(`"` + sandbox + `"`),
	}
	cb, _ := form.Open("")
	cb.Apply(form.Build(form.Snapshot{}, keys, nil))
	prov := &forgingProvider{}
	be, id := store.NewTestAria(t, "d", message.Patch{})
	a := figaro.NewAgent(figaro.Config{Backend: be, Projector: uiir.New(nil), ID: id, Provider: prov, Toolbox: box, ToolboxIn: in, Form: cb})
	ch, unsub := subscribeChan(a)
	defer unsub()
	submitPrompt(a, "go")
	timeout := time.After(5 * time.Second)
	for {
		select {
		case n := <-ch:
			if n.Method == rpc.MethodTurnDone {
				raw, _ := json.Marshal(n.Params)
				var done rpc.DoneEntry
				_ = json.Unmarshal(raw, &done)
				return prov, done.Reason, a
			}
		case <-timeout:
			t.Fatal("timeout waiting for turn.done")
		}
	}
}

func TestAToolboxThatCannotRebindFailsTheTurnWithoutRunningTheOldBox(t *testing.T) {
	var closed atomic.Int32
	old, oldBash := boxedTools(t, "a", &closed)
	prov, reason, a := runBoxed(t, "b", old, func(context.Context, string) (figaro.Toolbox, error) {
		return figaro.Toolbox{}, errors.New("box b is down")
	})
	defer a.Kill()
	if !strings.Contains(reason, "box b is down") {
		t.Fatalf("turn ended %q", reason)
	}
	if n := oldBash.ran.Load(); n != 0 {
		t.Fatalf("the old box ran %d tool calls after the move", n)
	}
	if n := prov.calls.Load(); n != 0 {
		t.Fatalf("the provider was asked %d times with no box to run its tools", n)
	}
}

func TestARebindClosesTheOldBoxAndKillClosesTheNewOne(t *testing.T) {
	var oldClosed, newClosed atomic.Int32
	old, oldBash := boxedTools(t, "a", &oldClosed)
	next, newBash := boxedTools(t, "b", &newClosed)
	var asked []string
	_, reason, a := runBoxed(t, "b", old, func(_ context.Context, box string) (figaro.Toolbox, error) {
		asked = append(asked, box)
		return next, nil
	})
	if strings.HasPrefix(reason, "error") {
		t.Fatalf("turn ended %q", reason)
	}
	if len(asked) != 1 || asked[0] != "b" {
		t.Fatalf("rebinds asked for %q, want one for b", asked)
	}
	if oldBash.ran.Load() != 0 || newBash.ran.Load() != 1 {
		t.Fatalf("old box ran %d, new box ran %d", oldBash.ran.Load(), newBash.ran.Load())
	}
	if oldClosed.Load() != 1 || newClosed.Load() != 0 {
		t.Fatalf("after the rebind: old closed %d, new closed %d", oldClosed.Load(), newClosed.Load())
	}
	a.Kill()
	if oldClosed.Load() != 1 || newClosed.Load() != 1 {
		t.Fatalf("after kill: old closed %d, new closed %d", oldClosed.Load(), newClosed.Load())
	}
}

func TestOneRoundBindsItsProviderAndToolsToTheSameBox(t *testing.T) {
	keys := map[string]json.RawMessage{
		"system.model":    json.RawMessage(`"mock"`),
		"system.provider": json.RawMessage(`"forging"`),
		"system.sandbox":  json.RawMessage(`"a"`),
	}
	cb, _ := form.Open("")
	cb.Apply(form.Build(form.Snapshot{}, keys, nil))
	moveTo := func(box string) {
		cb.Apply(form.Build(cb.Snapshot(), map[string]json.RawMessage{"system.sandbox": json.RawMessage(`"` + box + `"`)}, nil))
	}
	prov := &forgingProvider{}
	var provBox string
	factory := func(_ string, knobs provider.Knobs) (provider.Provider, error) {
		if provBox == "" {
			provBox = knobs.Sandbox
			moveTo("c")
		}
		return prov, nil
	}
	var closed atomic.Int32
	old, _ := boxedTools(t, "a", &closed)
	var toolBox string
	in := func(_ context.Context, box string) (figaro.Toolbox, error) {
		if toolBox == "" {
			toolBox = box
		}
		next, _ := boxedTools(t, box, &closed)
		return next, nil
	}
	be, id := store.NewTestAria(t, "d", message.Patch{})
	a := figaro.NewAgent(figaro.Config{Backend: be, Projector: uiir.New(nil), ID: id, Provider: prov, ProviderFactory: factory, Toolbox: old, ToolboxIn: in, Form: cb})
	defer a.Kill()
	moveTo("b")
	ch, unsub := subscribeChan(a)
	defer unsub()
	submitPrompt(a, "go")
	timeout := time.After(5 * time.Second)
	for {
		select {
		case n := <-ch:
			if n.Method != rpc.MethodTurnDone {
				continue
			}
			if provBox != "b" || toolBox != "b" {
				t.Fatalf("the first round built its provider for %q and its tools in %q, want both b", provBox, toolBox)
			}
			return
		case <-timeout:
			t.Fatal("timeout waiting for turn.done")
		}
	}
}
