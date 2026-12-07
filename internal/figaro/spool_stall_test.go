package figaro_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
)

// An acknowledged prompt survives a kill: the send answers only after the
// spool file holds the prompt, so a stalled disk delays the answer instead of
// letting a crash lose what the sender was told was accepted.
func TestAPromptIsAcknowledgedOnlyOnceTheSpoolHoldsIt(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	gate := make(chan struct{})
	figaro.HoldSpoolWrites(spool, gate)

	stubborn := &stubbornProvider{started: make(chan struct{}), release: make(chan struct{})}
	a := spoolAgent(t, be, id, spool, stubborn)
	released := false
	release := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(func() {
		release()
		close(stubborn.release)
		a.Kill()
	})

	acked := make(chan error, 1)
	go func() {
		acked <- a.SubmitPromptFrom(context.Background(), rpc.QuaRequest{Text: "kept across a kill"}, "")
	}()
	select {
	case <-acked:
		t.Fatal("the send was acknowledged while the spool write was still stalled")
	case <-time.After(300 * time.Millisecond):
	}

	release()
	select {
	case err := <-acked:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the send never answered after the disk recovered")
	}
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	require.NoError(t, err)
	require.Contains(t, string(data), "kept across a kill", "the acknowledgment came before the spool held the prompt")
}

func TestASendThatCannotBeSavedLeavesNothingToRunLater(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	gate := make(chan struct{})
	figaro.HoldSpoolWrites(spool, gate)

	stubborn := &stubbornProvider{started: make(chan struct{}), release: make(chan struct{})}
	a := spoolAgent(t, be, id, spool, stubborn)
	released := false
	release := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(func() {
		release()
		close(stubborn.release)
		a.Kill()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := a.SubmitPromptFrom(ctx, rpc.QuaRequest{Text: "never saved"}, "")
	require.ErrorContains(t, err, "not saved yet")

	release()
	a.FlushSpool()
	select {
	case <-stubborn.started:
		t.Fatal("a prompt the sender was told was not saved ran anyway")
	case <-time.After(500 * time.Millisecond):
	}
	data, rerr := os.ReadFile(filepath.Join(dir, id+".json"))
	if rerr == nil {
		require.NotContains(t, string(data), "never saved")
	}
}

func TestASendWithNoDeadlineStillAnswersWhenTheDiskStalls(t *testing.T) {
	defer figaro.SetSpoolLandBound(300 * time.Millisecond)()
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))
	gate := make(chan struct{})
	figaro.HoldSpoolWrites(spool, gate)

	stubborn := &stubbornProvider{started: make(chan struct{}), release: make(chan struct{})}
	a := spoolAgent(t, be, id, spool, stubborn)
	t.Cleanup(func() {
		close(gate)
		close(stubborn.release)
		a.Kill()
	})

	answered := make(chan error, 1)
	go func() {
		answered <- a.SubmitPromptFrom(context.Background(), rpc.QuaRequest{Text: "no deadline"}, "")
	}()
	select {
	case err := <-answered:
		require.ErrorContains(t, err, "not saved yet")
	case <-time.After(5 * time.Second):
		t.Fatal("a send with no deadline waited on a stalled disk without bound")
	}
}
