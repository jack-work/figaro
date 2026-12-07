package store

import (
	"bytes"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func irTexts(t *testing.T, be *XwalBackend, aria string) []string {
	t.Helper()
	log, err := be.OpenFigIR(aria)
	require.NoError(t, err)
	var texts []string
	for _, e := range log.Read() {
		for _, c := range e.Payload.Content {
			texts = append(texts, c.Text)
		}
	}
	return texts
}

func appendAckedInStall(t *testing.T, be *XwalBackend, aria, text string) {
	t.Helper()
	log, err := be.OpenFigIR(aria)
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role:    message.RoleInput,
		Content: []message.Content{message.TextContent(text)},
	}})
	require.NoError(t, err)
}

func TestAForkWaitsForItsParentsStalledSyncAndInheritsWhatItAcknowledged(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	parent := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	be.store.syncs.before = func(string) { <-gate }
	appendAckedInStall(t, be, parent, "acked during the stall")
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(gate)
	}()
	child, _, _, err := be.store.ForkWith(parent, 0, birthPatch("x"))
	require.NoError(t, err)
	require.Contains(t, irTexts(t, be, child), "acked during the stall",
		"the fork did not wait for its parent's sync and left out a record the parent acknowledged")
}

func TestAForkLeavesOutWhatItsParentCouldNotMakeDurableWithinTheBudget(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	parent := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	be.store.syncs.before = func(string) { <-gate }
	defer close(gate)
	appendAckedInStall(t, be, parent, "acked during a long stall")
	started := time.Now()
	child, _, _, err := be.store.ForkWith(parent, 0, birthPatch("x"))
	require.NoError(t, err)
	require.Less(t, time.Since(started), 2*syncWaitBudget+time.Second, "the fork waited out the stall")
	require.Contains(t, irTexts(t, be, parent), "acked during a long stall")
	require.NotContains(t, irTexts(t, be, child), "acked during a long stall",
		"the fork inherited a record its parent has not made durable")
}

func TestAForkWaitsForTheParentSyncsAskedBeforeItAndNotForLaterOnes(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 3 * time.Second
	t.Cleanup(func() { syncWaitBudget = budget })
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	parent := mustNewAriaTB(t, be)

	first, later := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{}, 8)
	var mu sync.Mutex
	calls := 0
	be.store.syncs.before = func(aria string) {
		if aria != parent {
			return
		}
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		entered <- struct{}{}
		if n == 1 {
			<-first
			return
		}
		<-later
	}
	appended := make(chan struct{}, 2)
	appendInStall := func(text string) {
		defer func() { appended <- struct{}{} }()
		log, err := be.OpenFigIR(parent)
		if err == nil {
			_, err = log.Append(arialog.Entry[message.Message]{Payload: message.Message{
				Role:    message.RoleInput,
				Content: []message.Content{message.TextContent(text)},
			}})
		}
		if err != nil {
			t.Errorf("append %q: %v", text, err)
		}
	}
	defer func() {
		close(later)
		<-appended
		<-appended
	}()

	go appendInStall("asked before the fork")
	<-entered
	type forked struct {
		child string
		err   error
	}
	done := make(chan forked, 1)
	go func() {
		child, _, _, err := be.store.ForkWith(parent, 0, birthPatch("x"))
		done <- forked{child, err}
	}()
	time.Sleep(100 * time.Millisecond)
	go appendInStall("asked after the fork")
	time.Sleep(50 * time.Millisecond)
	close(first)
	var f forked
	select {
	case f = <-done:
	case <-time.After(time.Second):
		t.Fatal("the fork chased a sync its parent asked for after the fork began")
	}
	require.NoError(t, f.err)
	texts := irTexts(t, be, f.child)
	require.Contains(t, texts, "asked before the fork")
	require.NotContains(t, texts, "asked after the fork")
}

func TestAForkSaysWhenItsParentsSyncsDidNotFinishInItsBudget(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	parent := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	be.store.syncs.before = func(string) { <-gate }
	defer close(gate)
	appendAckedInStall(t, be, parent, "acked during a long stall")
	require.ErrorIs(t, be.store.awaitParentSyncs(parent), errSyncPending,
		"a fork that leaves out acknowledged records must say so")
}

func TestAForkSaysWhenItsParentsSyncFailed(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	parent := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	boom := errors.New("input/output error")
	cs := be.store.syncs.get(syncKey{aria: parent, channel: "failing"}, func(uint64) error {
		<-gate
		return boom
	})
	require.NoError(t, cs.through(1, time.Millisecond))
	got := make(chan error, 1)
	go func() { got <- be.store.awaitParentSyncs(parent) }()
	time.Sleep(50 * time.Millisecond)
	close(gate)
	require.ErrorIs(t, <-got, boom)
}

func stalledSyncer(be *XwalBackend, aria, channel string, gate chan struct{}) *channelSyncer {
	return be.store.syncs.get(syncKey{aria: aria, channel: channel}, func(uint64) error {
		<-gate
		return nil
	})
}

func TestAForkReadsEveryParentSyncersAskedIndexBeforeItWaitsOnAny(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 3 * time.Second
	t.Cleanup(func() { syncWaitBudget = budget })
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	const parent = "p"
	first, later := make(chan struct{}), make(chan struct{})
	defer close(later)
	gated := func(channel string) *channelSyncer {
		calls := 0
		return be.store.syncs.get(syncKey{aria: parent, channel: channel}, func(uint64) error {
			calls++
			if calls == 1 {
				<-first
				return nil
			}
			<-later
			return nil
		})
	}
	a, b := gated("a"), gated("b")
	require.NoError(t, a.through(1, time.Millisecond))
	require.NoError(t, b.through(1, time.Millisecond))
	done := make(chan error, 1)
	go func() { done <- be.store.awaitParentSyncs(parent) }()
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, a.through(2, time.Millisecond))
	require.NoError(t, b.through(2, time.Millisecond))
	close(first)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("the fork waited for a sync one parent syncer was asked for after the fork began")
	}
}

func TestAForkWaitsOneBudgetForAllItsParentsSyncersTogether(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 400 * time.Millisecond
	t.Cleanup(func() { syncWaitBudget = budget })
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	const parent = "p"
	gate := make(chan struct{})
	defer close(gate)
	for _, ch := range []string{"a", "b", "c"} {
		require.NoError(t, stalledSyncer(be, parent, ch, gate).through(1, time.Millisecond))
	}
	started := time.Now()
	require.ErrorIs(t, be.store.awaitParentSyncs(parent), errSyncPending)
	require.Less(t, time.Since(started), 700*time.Millisecond, "each stalled syncer got its own budget")
}

func TestAForkLogsTheParentSyncsItLeftOut(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 50 * time.Millisecond
	t.Cleanup(func() { syncWaitBudget = budget })
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	const parent = "p"
	gate := make(chan struct{})
	defer close(gate)
	require.NoError(t, stalledSyncer(be, parent, "a", gate).through(1, time.Millisecond))
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	be.store.settleParent(parent)
	require.Contains(t, buf.String(), "left out of the fork")
	require.Contains(t, buf.String(), "parent=p")
}

func TestAbandonWaitsOutTheDeferredSyncsItOwes(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	aria := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	be.store.syncs.before = func(string) { <-gate }
	appendAckedInStall(t, be, aria, "acked before the abandon")
	time.AfterFunc(300*time.Millisecond, func() { close(gate) })
	require.NoError(t, be.Abandon(), "the abandon found a deferred sync still holding a head")
	for _, cs := range be.store.syncs.all() {
		cs.mu.Lock()
		running := cs.running
		cs.mu.Unlock()
		require.False(t, running, "the abandon returned with the deferred sync of %s still running", cs.key.channel)
	}
}
