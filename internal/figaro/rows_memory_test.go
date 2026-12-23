package figaro_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/tool"
	"github.com/jack-work/figaro/internal/uiir"
)

type memorySpyProvider struct {
	staticReplyProvider
	seen     chan *provider.RowsMemory
	calls    int
	outlives chan struct{}
	wrote    chan error
}

func (p *memorySpyProvider) Send(ctx context.Context, in provider.SendInput, bus provider.Bus) error {
	p.calls++
	first := p.calls == 1
	p.seen <- in.RowsMemory
	if p.outlives != nil {
		if first {
			bus.PushDelta(message.TextContent("streamed before the crash"))
			<-p.outlives
		} else {
			close(p.outlives)
		}
		err := provider.SendWhole(context.WithoutCancel(ctx), in.AriaID, in.RowsMemory, bus, func(context.Context, provider.Bus) error {
			return &provider.ThinkingRefused{Err: errors.New("bound to a different conversation")}
		})
		if first {
			p.wrote <- err
			return err
		}
	}
	return p.staticReplyProvider.Send(ctx, in, bus)
}

func wakes(b store.Backend, id string, p provider.Provider) *figaro.Agent {
	return figaro.NewAgent(figaro.Config{Projector: uiir.New(nil), ID: id, Provider: p, Backend: b, Tools: tool.NewRegistry()})
}

// What a figaro knows about its rows lasts from one turn to the next, ends
// when it sleeps, and is no other figaro's.
func TestAFigaroHasOneRowsMemoryWhileItIsAwake(t *testing.T) {
	prov := &memorySpyProvider{staticReplyProvider: staticReplyProvider{reply: "ok"}, seen: make(chan *provider.RowsMemory, 8)}
	turn := func(a *figaro.Agent) *provider.RowsMemory {
		t.Helper()
		ch, stop := subscribeChan(a)
		defer stop()
		submitPrompt(a, "go")
		waitDone(t, ch)
		return <-prov.seen
	}
	b, id := newBackedConversation(t)
	defer b.Close()
	a := wakes(b, id, prov)
	first := turn(a)
	require.NotNil(t, first)
	assert.Same(t, first, turn(a), "the next turn")
	a.Kill()

	again := wakes(b, id, prov)
	defer again.Kill()
	assert.NotSame(t, first, turn(again), "after a sleep")

	otherB, otherID := newBackedConversation(t)
	defer otherB.Close()
	other := wakes(otherB, otherID, prov)
	defer other.Kill()
	assert.NotSame(t, turn(again), turn(other), "another figaro")
}

// The loop of an agent crashes while its request still runs. The loop that is
// started again does not wait for that request, and the next turn runs beside
// it. Both write what they know of the rows, each into its own memory.
func TestARequestThatOutlivesACrashKeepsItsOwnRowsMemory(t *testing.T) {
	prov := &memorySpyProvider{
		staticReplyProvider: staticReplyProvider{reply: "ok"}, seen: make(chan *provider.RowsMemory, 8),
		outlives: make(chan struct{}), wrote: make(chan error, 1),
	}
	b, id := newBackedConversation(t)
	defer b.Close()
	a := wakes(b, id, prov)
	defer a.Kill()
	a.Subscribe(&panicOnceNotifier{})
	ch, _ := subscribeChan(a)
	submitPrompt(a, "go")
	require.Contains(t, waitDoneReason(t, ch), "crashed and was restarted")
	submitPrompt(a, "go on")
	waitDone(t, ch)
	select {
	case err := <-prov.wrote:
		assert.ErrorContains(t, err, "bound to a different conversation")
	case <-time.After(5 * time.Second):
		t.Fatal("the request of the crashed turn did not end")
	}
	before, after := <-prov.seen, <-prov.seen
	require.NotNil(t, after)
	assert.NotSame(t, before, after)
}
