package store

import (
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
	be.store.syncs.before = func() { <-gate }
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
	be.store.syncs.before = func() { <-gate }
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
