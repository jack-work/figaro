package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A write is acknowledged once its fsync runs past the quarter-second
// budget, and the fsync finishes in the background. Close must wait for
// it: closing the trunks under it either fails with an open head or leaves
// an acknowledged record without its fsync.
func TestCloseWaitsForAnAcknowledgedWritesFsync(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	aria := mustNewAriaTB(t, be)
	gate := make(chan struct{})
	be.store.syncs.before = func(string) { <-gate }
	appendAckedInStall(t, be, aria, "acked while its fsync stalls")

	closed := make(chan error, 1)
	go func() { closed <- be.Close() }()
	select {
	case err := <-closed:
		close(gate)
		t.Fatalf("Close returned (%v) while an acknowledged write's fsync was still running", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(gate)
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Close never returned after the fsync finished")
	}
}
