package xwal

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// movableFork is a fork that reads its first record from another figaro and
// may be moved under a second one, which reads the same.
func movableFork(t *testing.T, opts ...SpawnOption) (f *Trunks, trunk, node, under string) {
	t.Helper()
	f, root := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	say := func(id string, words ...string) {
		for _, w := range words {
			_, _, err := f.Append(id, 0, []byte(`"`+w+`"`), nil)
			require.NoError(t, err)
		}
	}
	say(root, "a", "b")
	h0, err := f.ForkAt(root, 1)
	require.NoError(t, err)
	say(h0, "h0a", "h0b")
	h1, err := f.ForkAt(h0, 2)
	require.NoError(t, err)
	say(h1, "h1")
	trunk, err = f.ForkAt(h1, 1, opts...)
	require.NoError(t, err)
	node, under = f.head(trunk), f.head(h1)
	require.NotEqual(t, under, f.idx.ParentOf(node), "setup: it already sits there")
	return f, trunk, node, under
}

// The marker of a newborn waits for its first segment. A move before that must
// reach the disk with it, and with the points the node was forked at.
func TestAMoveOfANodeWhoseBirthStillWaitsIsWrittenDown(t *testing.T) {
	f, trunk, node, under := movableFork(t, CommitWithFirstSegment())
	require.True(t, f.commits.pending(node), "setup: the birth is on the disk already")
	require.NoError(t, f.Reparent(node, under))
	require.NoError(t, f.CommitBirth(trunk))

	m, ok := readNodeMarker(f.irDir(node))
	require.True(t, ok)
	require.Equal(t, under, m.from, "the waiting marker undid the move")
	require.Greater(t, m.bases[f.main], uint64(1), "the marker lost where the node was forked")
	require.NoError(t, f.Refresh())
	require.Equal(t, under, f.idx.ParentOf(node))
}
