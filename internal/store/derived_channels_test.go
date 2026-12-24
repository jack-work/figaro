package store

import (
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
		transChannel("anthropic"): true, chanUI: true,
	} {
		require.Equal(t, want, derived(name), name)
	}
}
