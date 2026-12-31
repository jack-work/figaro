package figaro_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/uiir"
)

func sendQua(t *testing.T, a *figaro.Agent, req rpc.QuaRequest) (rpc.QuaResponse, error) {
	t.Helper()
	out, err := a.Handle(context.Background(), rpc.MethodQua, quaParams(t, req, ""))
	if err != nil {
		return rpc.QuaResponse{}, err
	}
	return out.(rpc.QuaResponse), nil
}

func timesSaid(msgs []message.Message, text string) int {
	n := 0
	for _, m := range msgs {
		if m.Role != message.RoleInput {
			continue
		}
		for _, c := range m.Content {
			n += strings.Count(c.Text, text)
		}
	}
	return n
}

func TestAMessageWithAnIDStandsOnceHoweverOftenItIsSent(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	first := newSpoolProvider(true)
	a := spoolAgent(t, be, id, spool, first)

	asked := rpc.QuaRequest{Text: "asked-once", ID: "m-1"}
	got, err := sendQua(t, a, asked)
	require.NoError(t, err)
	require.False(t, got.Repeated)
	first.await(t)

	waits := rpc.QuaRequest{Text: "waits-once", ID: "m-2"}
	var all sync.WaitGroup
	fresh := make(chan bool, 8)
	for range 8 {
		all.Add(1)
		go func() {
			defer all.Done()
			out, err := a.Handle(context.Background(), rpc.MethodQua, quaParams(t, waits, ""))
			if err == nil {
				fresh <- !out.(rpc.QuaResponse).Repeated
			}
		}()
	}
	all.Wait()
	close(fresh)
	taken := 0
	for f := range fresh {
		if f {
			taken++
		}
	}
	require.Equal(t, 1, taken, "eight sends of one id at once are one message")
	awaitQueued(t, a, 1)

	got, err = sendQua(t, a, asked)
	require.NoError(t, err)
	require.True(t, got.OK && got.Repeated, "a repeated id is answered, not refused: %+v", got)

	a.Cut()
	awaitState(t, a, figaro.StateSuspended)
	a.Kill()

	require.NoError(t, spool.Seat(id).HoldQua(quaParams(t, asked, ""), ""))
	require.NoError(t, spool.Seat(id).HoldQua(quaParams(t, waits, ""), ""))

	next := newSpoolProvider(false)
	b := spoolAgent(t, be, id, spool, next)
	defer b.Kill()
	for _, req := range []rpc.QuaRequest{asked, waits} {
		got, err = sendQua(t, b, req)
		require.NoError(t, err)
		require.True(t, got.Repeated, "%s after a restart: %+v", req.ID, got)
	}
	next.first(t)
	got, err = sendQua(t, b, rpc.QuaRequest{Text: "last-one"})
	require.NoError(t, err)
	require.False(t, got.Repeated)
	require.Eventually(t, func() bool { return timesSaid(b.Context(), "last-one") == 1 }, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, 1, timesSaid(b.Context(), "asked-once"))
	require.Equal(t, 1, timesSaid(b.Context(), "waits-once"))
}

func TestARepeatedLogEntryGetsThePlaceOfTheFirst(t *testing.T) {
	birth := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.KindKey: json.RawMessage(`"log"`)}, nil)
	be, id := store.NewTestAria(t, "d", birth)
	agent := func() *figaro.Agent {
		cb, _ := form.Open("")
		cb.Apply(birth)
		return figaro.NewAgent(figaro.Config{Projector: uiir.New(nil), ID: id, Backend: be, Form: cb})
	}
	a := agent()
	entry := rpc.QuaRequest{Text: "one entry", ID: "e-1"}
	first, err := sendQua(t, a, entry)
	require.NoError(t, err)
	require.NotZero(t, first.LT)
	again, err := sendQua(t, a, entry)
	require.NoError(t, err)
	require.True(t, again.Repeated)
	require.Equal(t, first.LT, again.LT)
	a.Kill()

	b := agent()
	defer b.Kill()
	again, err = sendQua(t, b, entry)
	require.NoError(t, err)
	require.True(t, again.Repeated)
	require.Equal(t, first.LT, again.LT)
	require.Len(t, entriesOf(b), 1)
}

func TestARefusedMessageLeavesItsIDFree(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	a := spoolAgent(t, be, id, figaro.NewSpool(filepath.Join(t.TempDir(), "spool")), newSpoolProvider(false))
	defer a.Kill()
	_, err := sendQua(t, a, rpc.QuaRequest{Text: " ", Exact: true, ID: "m-1"})
	require.Error(t, err)
	got, err := sendQua(t, a, rpc.QuaRequest{Text: "now with words", ID: "m-1"})
	require.NoError(t, err)
	require.False(t, got.Repeated)
	_, err = sendQua(t, a, rpc.QuaRequest{Text: "x", ID: strings.Repeat("i", rpc.MaxQuaID+1)})
	require.ErrorContains(t, err, "at most 128 bytes")
}
