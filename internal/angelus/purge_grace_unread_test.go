package angelus

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/store"
)

func purgeGraceRig(t *testing.T, memory config.MemoryConfig) (a *Angelus, fault *FormFault, boxed, outside string) {
	t.Helper()
	fault = NewFormFault(store.NewTestBackend(t))
	outfit, err := fault.CreateOutfit("o", form.Patch{})
	require.NoError(t, err)
	boxed, err = fault.CreateConversation(outfit)
	require.NoError(t, err)
	outside, err = fault.CreateConversation(outfit)
	require.NoError(t, err)
	applyKeys(t, fault.XwalBackend, boxed, map[string]any{"system.sandbox": "judge"})
	boxes := map[string]config.BoxConfig{"judge": {PurgeGrace: "720h"}}
	return &Angelus{Backend: fault, Settings: &config.Loaded{Config: config.Config{
		Memory: memory, Sandbox: config.SandboxConfig{Boxes: boxes}}}}, fault, boxed, outside
}

// A box may keep what was reaped longer than the daemon does. While the form
// cannot be read nobody knows the box, and the daemon's shorter term is not
// the answer.
func TestAReapedFigaroWhoseBoxCannotBeReadIsNotPastItsGrace(t *testing.T) {
	a, fault, boxed, outside := purgeGraceRig(t, config.MemoryConfig{})
	now := time.Now()
	reaped := func(id string, ago time.Duration) reapedGroup {
		return reapedGroup{root: id, atMS: now.Add(-ago).UnixMilli(), nodes: []string{id}}
	}
	const afterTheDaemons, afterTheBoxs = 200 * time.Hour, 721 * time.Hour
	require.True(t, a.pastGrace(reaped(outside, afterTheDaemons), now), "control: outside a box the daemon's term counts")
	require.False(t, a.pastGrace(reaped(boxed, afterTheDaemons), now), "control: the box keeps it longer")
	require.True(t, a.pastGrace(reaped(boxed, afterTheBoxs), now), "control: the box's term ends too")

	fault.Break(boxed)
	require.False(t, a.pastGrace(reaped(boxed, afterTheDaemons), now), "it would be purged before its time")
}

// A lifetime that is spent marks a figaro where its box or the daemon gives a
// grace, and deletes it at once where neither does.
func TestAFigaroWhoseBoxCannotBeReadIsNotDeletedAtOnce(t *testing.T) {
	none := 0
	a, fault, boxed, outside := purgeGraceRig(t, config.MemoryConfig{ReapedGraceHours: &none})
	var removed []string
	a.RemoveAria = func(id string, _ bool) error { removed = append(removed, id); return nil }
	take := func(id string) error { return a.take(fault, store.TTLEntry{ID: id}, []string{id}) }
	require.NoError(t, take(outside))
	require.Equal(t, []string{outside}, removed, "control: outside a box there is no grace here")

	fault.Break(boxed)
	require.ErrorIs(t, take(boxed), errFormFault)
	require.Equal(t, []string{outside}, removed)
}

func TestAKillOfAFigaroWhoseBoxCannotBeReadKeepsItAsLongAsAnyBoxWould(t *testing.T) {
	a, fault, boxed, outside := purgeGraceRig(t, config.MemoryConfig{})
	h := &handlers{angelus: a, config: a.Settings}
	require.Equal(t, a.Settings.KillGrace(), h.killGrace(outside, 0), "control")
	require.Equal(t, 720*time.Hour, h.killGrace(boxed, 0), "control: the box's own")

	fault.Break(boxed)
	require.Equal(t, 720*time.Hour, h.killGrace(boxed, 0))
	require.Equal(t, time.Hour, h.killGrace(boxed, time.Hour), "a term that was asked for stands")
}

func TestAFigaroWhoseBoxCannotBeReadStandsUnderNoOther(t *testing.T) {
	a, fault, boxed, outside := purgeGraceRig(t, config.MemoryConfig{})
	fault.Break(boxed)
	require.False(t, hierarchy.Move{Node: boxed, To: outside, ToFigaro: true}.Fits(a.placement))
	require.False(t, hierarchy.Move{Node: outside, To: boxed, ToFigaro: true}.Fits(a.placement))
	require.True(t, hierarchy.Move{Node: boxed, To: "root"}.Fits(a.placement), "nothing holds it from the top")
	require.Equal(t, boxed, a.otherSandboxIn([]string{outside, boxed}, outside))
}
