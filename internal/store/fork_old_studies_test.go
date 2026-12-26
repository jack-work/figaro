package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/stretchr/testify/require"
)

type oldBoard struct {
	be            *XwalBackend
	parent        string
	whole, narrow string
}

// The parent's board held its studies as 0.104 wrote them until turn 5, and
// was keyed at its head as the upgrade does it.
func parentKeyedAtItsHead(t *testing.T, studiesKey string, more map[string]string) oldBoard {
	t.Helper()
	be, parent, log := newConversation(t)
	b := oldBoard{be: be, parent: parent}
	for _, into := range []*string{&b.whole, &b.narrow} {
		id, _, err := be.CreateForm("", setPatch(map[string]string{"goal": "a", "private": "p"}))
		require.NoError(t, err)
		*into = id
	}
	old := map[string]string{
		studiesKey:                         asJSON([]string{b.whole, b.narrow}),
		form.StudyKeysKey + "." + b.narrow: asJSON([]string{"goal"}),
	}
	for k, v := range more {
		old[k] = v
	}
	applyTB(t, be, parent, old)
	for i := range 6 {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	snap, err := be.FormState(parent)
	require.NoError(t, err)
	keyed, _ := form.StudiesKeyed(snap)
	require.False(t, keyed.IsIdentity(), "the fixture's board is not in the old shape")
	_, err = be.ApplyFormPrivileged(parent, keyed)
	require.NoError(t, err)
	for i := 6; i < 9; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	return b
}

func (b oldBoard) requireStudies(t *testing.T, child string) {
	t.Helper()
	snap, err := b.be.FormState(child)
	require.NoError(t, err)
	ids, err := form.ReadStudies(snap)
	require.NoError(t, err)
	want := []string{b.whole, b.narrow}
	slices.Sort(want)
	require.Equal(t, want, ids)
	require.Equal(t, []string{"goal"}, form.StudyKeys(snap, b.narrow))
	require.Nil(t, form.StudyKeys(snap, b.whole))
	for _, src := range want {
		require.Contains(t, studiers(b.be, src), bare(child), "the child is not in the index of %s", src)
	}
}

func TestAForkCutBeforeTheUpgradeKeepsItsStudies(t *testing.T) {
	for _, key := range []string{StudiesKey, "system.studies"} {
		t.Run(key, func(t *testing.T) {
			b := parentKeyedAtItsHead(t, key, nil)
			child, _, err := b.be.ForkWith(b.parent, 4, birth("c"))
			require.NoError(t, err)
			b.requireStudies(t, child)
		})
	}
}

func TestABoundForkCutBeforeTheUpgradeKeepsItsStudies(t *testing.T) {
	b := parentKeyedAtItsHead(t, StudiesKey, nil)
	var bounded form.Snapshot
	child, _, err := b.be.ForkWith(b.parent, 4, birth("c"), BoundBy(func(s form.Snapshot) (message.Patch, error) {
		bounded = s
		return message.Patch{}, nil
	}))
	require.NoError(t, err)
	b.requireStudies(t, child)
	ids, err := form.ReadStudies(bounded)
	require.NoError(t, err)
	require.Len(t, ids, 2, "the bound judged a board without its studies")
}

func TestAForkOfAWarmParentCutBeforeTheUpgradeKeepsItsStudies(t *testing.T) {
	be, gate, parent, log := gatedConversation(t)
	b := oldBoard{be: be, parent: parent}
	for _, into := range []*string{&b.whole, &b.narrow} {
		id, _, err := be.CreateForm("", setPatch(map[string]string{"goal": "a"}))
		require.NoError(t, err)
		*into = id
	}
	for i := range 6 {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(parent))
	applyTB(t, be, parent, map[string]string{
		StudiesKey:                         asJSON([]string{b.whole, b.narrow}),
		form.StudyKeysKey + "." + b.narrow: asJSON([]string{"goal"}),
	})
	for i := 6; i < 9; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	snap, err := be.FormState(parent)
	require.NoError(t, err)
	keyed, _ := form.StudiesKeyed(snap)
	_, err = be.ApplyFormPrivileged(parent, keyed)
	require.NoError(t, err)
	for i := 9; i < 12; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	child, _, err := be.ForkWith(parent, 9, birth("c"))
	require.NoError(t, err)
	snap, err = be.FormState(child)
	require.NoError(t, err)
	ids, err := form.ReadStudies(snap)
	require.NoError(t, err, "the parent's board, taken at the cut, brought the old lists back")
	require.ElementsMatch(t, []string{b.whole, b.narrow}, ids)
	require.Equal(t, []string{"goal"}, form.StudyKeys(snap, b.narrow))
}

func TestAForkCutBeforeTheUpgradeOpensNoScopes(t *testing.T) {
	b := parentKeyedAtItsHead(t, StudiesKey, map[string]string{form.GrantsKey: `["figaro:*"]`})
	child, _, err := b.be.ForkWith(b.parent, 4, birth("c"))
	require.NoError(t, err)
	closed := func(when string) {
		t.Helper()
		snap, err := b.be.FormState(child)
		require.NoError(t, err)
		require.False(t, snap.Has(form.ScopesKey), "%s: the old list of grants became scopes", when)
		raw, _ := snap.Get(form.GrantsKey)
		require.JSONEq(t, `["figaro:*"]`, string(raw), when)
	}
	closed("at birth")
	b.be.ReconcileStudyIndex()
	closed("behind the pass")
	b.requireStudies(t, child)
}

func TestAForkCutBeforeTheUpgradeOutlivesADeletedSource(t *testing.T) {
	b := parentKeyedAtItsHead(t, StudiesKey, nil)
	require.NoError(t, b.be.Remove(b.whole, false))
	child, _, err := b.be.ForkWith(b.parent, 4, birth("c"))
	require.NoError(t, err)
	snap, err := b.be.FormState(child)
	require.NoError(t, err)
	_, err = form.ReadStudies(snap)
	require.NoError(t, err)
	require.Contains(t, form.Studies(snap), b.narrow)
}

func TestAForkCutBehindTheUpgradeTakesNoStudyPatch(t *testing.T) {
	b := parentKeyedAtItsHead(t, StudiesKey, nil)
	child, _, err := b.be.ForkWith(b.parent, 0, birth("c"))
	require.NoError(t, err)
	b.requireStudies(t, child)
	ps, err := b.be.FormPatchesBetween(child, 0, ^uint64(0)>>1)
	if err == nil && len(ps) > 0 {
		_, touched := ps[len(ps)-1].Patch.Entry(StudiesKey)
		require.False(t, touched)
	}
}
