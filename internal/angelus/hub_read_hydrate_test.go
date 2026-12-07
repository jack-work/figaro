package angelus

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/stretchr/testify/require"
)

// stallingAgent stands in for an agent just woken for a ~300k-token aria:
// its first read would materialize the whole history (hydrate), which on a
// loaded daemon took up to 98 s. Handle blocks until released.
type stallingAgent struct {
	hydrated atomic.Bool
	release  chan struct{}
	handled  chan string
}

func (s *stallingAgent) Handle(ctx context.Context, method string, _ json.RawMessage) (any, error) {
	s.handled <- method
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return "agent", nil
}

func (s *stallingAgent) Hydrated() bool { return s.hydrated.Load() }

func newStallingHub(t *testing.T, hydrated bool) (*ariaHub, *stallingAgent) {
	t.Helper()
	ag := &stallingAgent{release: make(chan struct{}), handled: make(chan string, 4)}
	ag.hydrated.Store(hydrated)
	t.Cleanup(func() { close(ag.release) })
	hb := newAriaHub("00000000000000000000000000000001")
	hb.agent = ag
	hb.read = func(_ context.Context, _ string, method string, _ json.RawMessage) (any, bool, error) {
		return "store", true, nil
	}
	return hb, ag
}

func TestRead_UnhydratedAgentIsReadFromTheStoreWithoutWaiting(t *testing.T) {
	hb, ag := newStallingHub(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	v, err := hb.routeTo(ctx, rpc.MethodRead, json.RawMessage(`{}`))
	require.NoError(t, err, "the read waited on the stalled agent instead of the store")
	require.Equal(t, "store", v)
	require.Less(t, time.Since(start), time.Second)
	select {
	case m := <-ag.handled:
		t.Fatalf("an unhydrated agent was asked to serve %s", m)
	default:
	}
}

func TestRead_HydratedAgentStillAnswersForItself(t *testing.T) {
	hb, ag := newStallingHub(t, true)
	done := make(chan any, 1)
	go func() {
		v, _ := hb.routeTo(context.Background(), rpc.MethodRead, json.RawMessage(`{}`))
		done <- v
	}()
	select {
	case m := <-ag.handled:
		require.Equal(t, rpc.MethodRead, m)
	case <-time.After(2 * time.Second):
		t.Fatal("a hydrated agent was bypassed: it holds the in-flight turn")
	}
	ag.release <- struct{}{}
	require.Equal(t, "agent", <-done)
}

func TestRead_AgentMethodsStillGoToTheAgent(t *testing.T) {
	hb, ag := newStallingHub(t, false)
	go func() { _, _ = hb.routeTo(context.Background(), rpc.MethodQua, json.RawMessage(`{}`)) }()
	select {
	case m := <-ag.handled:
		require.Equal(t, rpc.MethodQua, m)
	case <-time.After(2 * time.Second):
		t.Fatal("a turn method was not routed to the agent")
	}
	ag.release <- struct{}{}
}

func TestRead_OnlyFigaroReadBypassesAnUnhydratedAgent(t *testing.T) {
	for _, method := range []string{rpc.MethodForm, rpc.MethodContext} {
		hb, ag := newStallingHub(t, false)
		go func() { _, _ = hb.routeTo(context.Background(), method, json.RawMessage(`{"intrinsic":"runtime"}`)) }()
		select {
		case m := <-ag.handled:
			require.Equal(t, method, m)
		case <-time.After(2 * time.Second):
			t.Fatalf("%s skipped a live agent: its intrinsics read as dormant", method)
		}
		ag.release <- struct{}{}
	}
}

func TestRead_AnAgentThatHydratesDuringTheStoreReadAnswersInstead(t *testing.T) {
	hb, ag := newStallingHub(t, false)
	hb.read = func(_ context.Context, _ string, _ string, _ json.RawMessage) (any, bool, error) {
		ag.hydrated.Store(true)
		return "store", true, nil
	}
	done := make(chan any, 1)
	go func() {
		v, _ := hb.routeTo(context.Background(), rpc.MethodRead, json.RawMessage(`{}`))
		done <- v
	}()
	select {
	case m := <-ag.handled:
		require.Equal(t, rpc.MethodRead, m)
	case <-time.After(2 * time.Second):
		t.Fatal("a store page was returned after the agent hydrated: it can carry an open turn as sealed")
	}
	ag.release <- struct{}{}
	require.Equal(t, "agent", <-done)
}
