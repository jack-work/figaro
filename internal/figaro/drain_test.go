package figaro_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/tool"
	"github.com/jack-work/figaro/internal/uiir"
)

func toolRoundAgent(t *testing.T) (*figaro.Agent, *blockingSteeringTool, *staggeredProvider) {
	t.Helper()
	bt := &blockingSteeringTool{started: make(chan struct{}), release: make(chan struct{})}
	reg := tool.NewRegistry()
	require.NoError(t, reg.Register(bt))
	prov := &staggeredProvider{
		tools:     []specTool{{id: "tc_drain", name: "steer", args: map[string]interface{}{}}},
		streamEnd: 10 * time.Millisecond,
	}
	cb, _ := form.Open("")
	cb.Apply(form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"system.model":    json.RawMessage(`"mock"`),
		"system.provider": json.RawMessage(`"staggered"`),
	}, nil))
	be, id := store.NewTestAria(t, "d", message.Patch{})
	a := figaro.NewAgent(figaro.Config{Backend: be, Projector: uiir.New(nil), ID: id, Provider: prov, Tools: reg, Form: cb})
	t.Cleanup(a.Kill)
	submitPrompt(a, "run the tool")
	select {
	case <-bt.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the tool never started")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !hasToolInvoke(a.Context()) {
		if time.Now().After(deadline) {
			t.Fatal("the assistant message asking for the tool was never logged")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return a, bt, prov
}

func hasToolInvoke(msgs []message.Message) bool {
	for _, m := range msgs {
		if m.Role == message.RoleOutput && len(assistantInvokes(m)) > 0 {
			return true
		}
	}
	return false
}

func assistantInvokes(m message.Message) []message.Content {
	var out []message.Content
	for _, c := range m.Content {
		if c.Type == message.ContentToolInvoke {
			out = append(out, c)
		}
	}
	return out
}

func toolResultOf(t *testing.T, msgs []message.Message, id string) message.Content {
	t.Helper()
	for _, m := range msgs {
		for _, c := range m.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == id {
				return c
			}
		}
	}
	t.Fatalf("no result for %s in the log", id)
	return message.Content{}
}

// A drain lets a round whose assistant message is logged run its tools to the
// end: the result is the tool's own, and no model call follows it.
func TestADrainedRoundKeepsItsToolResultAndAsksTheModelNothingMore(t *testing.T) {
	a, bt, prov := toolRoundAgent(t)

	a.Drain()
	time.Sleep(100 * time.Millisecond)
	require.NotEqual(t, figaro.StateSuspended, a.Info().State, "the drain cut a tool whose call was already logged")
	close(bt.release)
	awaitState(t, a, figaro.StateSuspended)

	got := toolResultOf(t, a.Context(), "tc_drain")
	require.False(t, got.IsError, "the drained tool's result was replaced: %q", got.Text)
	require.Equal(t, "tool done", got.Text)
	require.Equal(t, int32(1), prov.calls.Load(), "a drained turn asked the model again after its tools")
}

// A prompt sent while a drained tool runs is not folded into the turn the
// drain is ending: it waits in the queue for the next daemon.
func TestAPromptSentDuringADrainedToolWaitsInTheQueue(t *testing.T) {
	a, bt, _ := toolRoundAgent(t)

	a.Drain()
	submitSteer(a, "after the drain")
	close(bt.release)
	awaitState(t, a, figaro.StateSuspended)

	_, ok := inputContent(a.Context(), "after the drain")
	require.False(t, ok, "a prompt sent during the drain was logged into the drained turn")
	_, queued := a.QueuedPrompts(false)
	require.Len(t, queued, 1)
	require.Equal(t, "after the drain", queued[0].Text)
}

// The cut is the drain's end: a tool still running is cancelled and the log
// says so.
func TestACutInterruptsARunningTool(t *testing.T) {
	a, _, _ := toolRoundAgent(t)

	a.Cut()
	awaitState(t, a, figaro.StateSuspended)

	got := toolResultOf(t, a.Context(), "tc_drain")
	require.True(t, got.IsError)
	require.Contains(t, got.Text, figaro.InterruptedToolNotice)
}

// A model stream in flight holds nothing worth waiting for: the drain cancels
// it at once.
func TestADrainCancelsAStreamInFlight(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	prov := newSpoolProvider(true)
	a := spoolAgent(t, be, id, nil, prov)
	defer a.Kill()
	a.SubmitPrompt(rpc.QuaRequest{Text: "think"})
	prov.await(t)

	a.Drain()
	awaitState(t, a, figaro.StateSuspended)
}

func inputContent(msgs []message.Message, text string) (message.Content, bool) {
	for _, m := range msgs {
		if m.Role != message.RoleInput {
			continue
		}
		for _, c := range m.Content {
			if strings.Contains(c.Text, text) {
				return c, true
			}
		}
	}
	return message.Content{}, false
}

// A qua to a dormant aria while the daemon drains is held in the spool with
// who sent it, and the next agent asks it as if it had come in live.
// A dormant aria's spool may already hold a cut turn and a queue from its
// last agent: what the drain holds joins them, after them, and loses neither.
// A held prompt that reached the log before a crash is not asked a second time.
// An exact prompt with nothing in it is refused when it is held, as it is live.
// A worker's delivery held for a dormant seat counts as delivered, so a retry
// is recognised, and reaches the next agent with its id.
// A succession prompt held in the spool keeps its handoff mark: the turn it
// starts is the final handoff turn the succession waits for.
type finishingProvider struct {
	pushed  chan struct{}
	release chan struct{}
}

func (p *finishingProvider) Name() string        { return "mock" }
func (p *finishingProvider) Fingerprint() string { return "mock/v0" }
func (p *finishingProvider) SetModel(string)     {}
func (p *finishingProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (p *finishingProvider) Send(_ context.Context, _ provider.SendInput, bus provider.Bus) error {
	msg := message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent("all done")}, StopReason: message.StopEnd}
	bus.PushMessageEnd(string(msg.StopReason))
	bus.PushFigaro(msg)
	close(p.pushed)
	<-p.release
	return nil
}

// A turn whose last answer is already logged when the drain arrives finishes
// as it would have: the next agent has nothing to resume.
func TestATurnThatFinishesDuringTheDrainIsNotResumed(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	prov := &finishingProvider{pushed: make(chan struct{}), release: make(chan struct{})}
	a1 := spoolAgent(t, be, id, spool, prov)
	a1.SubmitPrompt(rpc.QuaRequest{Text: "answer me"})
	<-prov.pushed

	a1.Drain()
	close(prov.release)
	awaitState(t, a1, figaro.StateSuspended)
	a1.Kill()

	next := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, next)
	defer a2.Kill()
	next.quiet(t, 300*time.Millisecond, "a turn that finished during the drain was resumed")
}
