package figaro_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/uiir"
)

func quaParams(t *testing.T, req rpc.QuaRequest, caller string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &m))
	if caller != "" {
		m[rpc.CallerKey], _ = json.Marshal(caller)
	}
	out, err := json.Marshal(m)
	require.NoError(t, err)
	return out
}

func TestAPromptHeldDuringTheDrainIsAskedByTheNextAgentWithItsSender(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	caller := strings.Repeat("ab", 16)

	require.NoError(t, spool.Seat(id).HoldQua(quaParams(t, rpc.QuaRequest{Text: "held for later"}, caller), "user:1000"))

	next := newSpoolProvider(false)
	a := spoolAgent(t, be, id, spool, next)
	defer a.Kill()
	require.Contains(t, next.await(t), "held for later")
	got, ok := inputContent(a.Context(), "held for later")
	require.True(t, ok)
	require.Equal(t, caller, got.Sender)
	require.Equal(t, "user:1000", got.Principal)
}

func TestAPromptHeldDuringTheDrainJoinsWhatTheSpoolHeld(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))

	first := newSpoolProvider(true)
	a1 := spoolAgent(t, be, id, spool, first)
	a1.SubmitPrompt(rpc.QuaRequest{Text: "first"})
	first.await(t)
	a1.SubmitPrompt(rpc.QuaRequest{Text: "queued"})
	awaitQueued(t, a1, 1)
	a1.Cut()
	awaitState(t, a1, figaro.StateSuspended)
	a1.Kill()

	seat := spool.Seat(id)
	require.NoError(t, seat.HoldQua(quaParams(t, rpc.QuaRequest{Text: "held"}, ""), ""))
	require.NoError(t, seat.SubmitFailureNotice(strings.Repeat("cd", 16), "a child failed"))

	next := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, next)
	defer a2.Kill()
	next.first(t)
	var order []string
	for _, m := range a2.Context() {
		if m.Role != message.RoleInput {
			continue
		}
		for _, c := range m.Content {
			order = append(order, c.Text)
		}
	}
	joined := strings.Join(order, "\n")
	at := func(want string) int {
		i := strings.Index(joined, want)
		if i < 0 {
			t.Fatalf("%q never reached the log: %q", want, order)
		}
		return i
	}
	require.Less(t, at(figaro.ResumeNotice), at("queued"))
	require.Less(t, at("queued"), at("held"), "a held prompt jumped the queue it joined")
	require.Less(t, at("held"), at("a child failed"), "what the drain took is not in the order it came")
}

func TestAHeldPromptThatLandedIsNotAskedTwice(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	require.NoError(t, spool.Seat(id).HoldQua(quaParams(t, rpc.QuaRequest{Text: "once"}, ""), ""))
	before, err := os.ReadFile(filepath.Join(dir, id+".json"))
	require.NoError(t, err)

	asked := newSpoolProvider(false)
	a1 := spoolAgent(t, be, id, spool, asked)
	require.Contains(t, asked.await(t), "once")
	awaitState(t, a1, "idle")
	a1.Kill()
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".json"), before, 0o600))

	again := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, again)
	defer a2.Kill()
	again.quiet(t, 300*time.Millisecond, "a held prompt already in the log was asked again")
}

func TestAnEmptyExactPromptIsRefusedWhenHeld(t *testing.T) {
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	err := spool.Seat("x").HoldQua(quaParams(t, rpc.QuaRequest{Text: "\n", Exact: true}, ""), "")
	require.Error(t, err)
	ids, lerr := spool.Arias()
	require.NoError(t, lerr)
	require.Empty(t, ids)
}

func TestADeliveryHeldDuringTheDrainIsCountedAndDelivered(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	seat := spool.Seat(id)
	require.NoError(t, seat.SubmitDelivery("user:1000", "msg-7", "from the worker"))
	require.Equal(t, []string{"msg-7"}, seat.UnansweredDeliveries())

	next := newSpoolProvider(false)
	a := spoolAgent(t, be, id, spool, next)
	defer a.Kill()
	require.Contains(t, next.await(t), "from the worker")
	got, ok := inputContent(a.Context(), "from the worker")
	require.True(t, ok)
	require.Equal(t, "msg-7", got.Delivery)
}

func TestASpooledHandoffPromptStillAsksForTheHandoff(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	require.NoError(t, spool.Seat(id).SubmitSuccessionPrompt("angelus", "write your handoff", true))

	ended := make(chan figaro.TurnEnd, 4)
	a := figaro.NewAgent(figaro.Config{
		Projector: uiir.New(nil), ID: id, Provider: newSpoolProvider(false), Backend: be, Spool: spool,
		TurnEnded: func(e figaro.TurnEnd) { ended <- e },
	})
	defer a.Kill()
	a.Redeliver()
	select {
	case e := <-ended:
		require.True(t, e.Handoff, "the spool dropped the handoff mark")
	case <-time.After(10 * time.Second):
		t.Fatal("the held succession prompt never ran")
	}
}
