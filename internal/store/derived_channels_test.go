package store

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// A fork goes on without a derived channel that cannot be read and is refused
// for any other, so a channel that holds the only copy must never be named
// here, and one the store does not know counts as such.
func TestTheStoreSaysWhichChannelsAreDerived(t *testing.T) {
	derived := storeOptions(0).Derived
	require.NotNil(t, derived)
	for name, want := range map[string]bool{
		chanIR: false, chanForm: false, "unheard-of": false,
		transChannel("anthropic"): true, chanUI: false,
	} {
		require.Equal(t, want, derived(name), name)
	}
}

// What a figaro was shown of the forms it studies is written once and nowhere
// else, so a fork is not born without it. A translation is drawn again.
func TestAForkIsNotBornWithoutTheStudyRowsOfItsParent(t *testing.T) {
	for name, tc := range map[string]struct {
		channel string
		refused bool
	}{
		"the study rows do not open":  {chanUI, true},
		"a translation does not open": {transChannel("anthropic"), false},
	} {
		t.Run(name, func(t *testing.T) {
			b, parent, _, _, open := shutChannel(t, tc.channel, func(b *XwalBackend) string {
				id := newWatchers(t, b, 1)[0]
				lt := talk(t, b, id, 1, "alpha")
				require.NoError(t, b.PutStudyRow(id, lt, json.RawMessage(`{"shown":"once"}`)))
				return id
			})
			_, _, err := b.ForkWith(parent, 0, birth("child"))
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, os.ErrPermission)
			open()
			child, _, err := b.ForkWith(parent, 0, birth("child"))
			require.NoError(t, err)
			rows, err := b.OpenStudyDeltas(child)
			require.NoError(t, err)
			require.Equal(t, 1, rows.Len())
		})
	}
}
