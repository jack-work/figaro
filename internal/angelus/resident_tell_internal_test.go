package angelus

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/figaro"
)

type busyStudier struct {
	id   string
	told chan string
}

func (b *busyStudier) ID() string              { return b.id }
func (b *busyStudier) Drain()                  {}
func (b *busyStudier) Cut()                    {}
func (b *busyStudier) Halt() bool              { return false }
func (b *busyStudier) Info() figaro.FigaroInfo { return figaro.FigaroInfo{ID: b.id, State: "active"} }
func (b *busyStudier) Kill()                   {}
func (b *busyStudier) TellStudyLeft(formID string) <-chan error {
	b.told <- formID
	return make(chan error, 1)
}

// Studiers deep in long turns must not hold a move for the bound once per
// studier: the whole move waits at most one bound, and every studier still has
// the tell queued for its next round boundary.
func TestBusyStudiersHoldAMoveForOneBoundInAll(t *testing.T) {
	a := &Angelus{Registry: NewRegistry()}
	h := &handlers{angelus: a}
	busy := make([]*busyStudier, 3)
	for i := range busy {
		busy[i] = &busyStudier{id: string(rune('a' + i)), told: make(chan string, 1)}
		require.NoError(t, a.Registry.Register(busy[i]))
	}

	teller := h.residentTeller()
	start := time.Now()
	for _, b := range busy {
		handled, err := teller.TellResident(b.id, "moved")
		require.True(t, handled)
		require.Error(t, err)
	}
	took := time.Since(start)

	require.Less(t, took, residentTellBound+time.Second, "each busy studier held the move for its own bound")
	for _, b := range busy {
		require.Equal(t, "moved", <-b.told, "a timed-out tell was not left queued")
	}
}
