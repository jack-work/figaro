package angelus

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

// The warning has to fire before the runtime is pinned at the limit, and never
// when no limit is set.
func TestUnderPressureNeedsALimitAndAThreshold(t *testing.T) {
	require.False(t, underPressure(900, 0, memPressureHigh))
	require.False(t, underPressure(900, math.MaxInt64, memPressureHigh))
	require.False(t, underPressure(800, 1000, memPressureHigh))
	require.True(t, underPressure(850, 1000, memPressureHigh))
	require.True(t, underPressure(990, 1000, memPressureHigh))
}

func TestMemStatusReportsTheLiveHeapAndTheForms(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = be.Close() })
	a := New(Config{RuntimeDir: t.TempDir(), Backend: be})
	runtime.GC()

	st := a.MemStatus()
	require.Positive(t, st.HeapLiveBytes, "live heap from runtime/metrics unread: %+v", st)
	require.False(t, st.MemPressure, "a fresh test process is not at its limit")
	require.Zero(t, st.ResidentForms, "no form opened yet")
}

func TestPressureShedsWhenItBeginsAndAgainWhileItLasts(t *testing.T) {
	var e memEpisode
	at := time.Unix(0, 0)
	see := func(live uint64, after time.Duration) string {
		at = at.Add(after)
		began, sheds, ended := e.observe(live, 1000, at)
		return fmt.Sprintf("began=%t sheds=%t ended=%t", began, sheds, ended)
	}
	const quiet = "began=false sheds=false ended=false"
	require.Equal(t, quiet, see(900, memPressureSample))
	require.Equal(t, quiet, see(900, memPressureSample))
	require.Equal(t, "began=true sheds=true ended=false", see(900, memPressureSample))
	require.Equal(t, quiet, see(900, memPressureSample), "one shed at a time")
	require.Equal(t, quiet, see(800, memPressureSample), "between the marks the episode goes on")
	for range memPressureRuns - 1 {
		require.Equal(t, quiet, see(900, memPressureShed))
	}
	require.Equal(t, "began=false sheds=true ended=false", see(900, memPressureSample))
	require.Equal(t, "began=false sheds=false ended=true", see(700, memPressureSample))
	require.Equal(t, quiet, see(700, memPressureSample))
}

func TestSheddingLetsGoOfTheFormsNobodyHolds(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = be.Close() })
	a := New(Config{RuntimeDir: t.TempDir(), Backend: be})
	for range 5 {
		id, _, err := be.ForkWith("", 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"cold"`)}, nil))
		require.NoError(t, err)
		_, err = be.FormState(id)
		require.NoError(t, err)
	}
	require.GreaterOrEqual(t, be.FormResidency().Forms, 5)
	a.shedCaches(readHeap().live)
	require.Zero(t, be.FormResidency().Forms)
}
