package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestADrawnTreeThatCannotBeReadDoesNotOpenEmpty(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	const idle = 5 * time.Millisecond
	before := HandleIdleForTest()
	SetHandleIdle(idle)
	t.Cleanup(func() { SetHandleIdle(before) })
	root := t.TempDir()
	tree, be := openTopoIn(t, root, tree())
	require.NoError(t, tree.Write(map[string]string{"D": "B"}, nil))
	want := tree.Edges()
	require.NotEmpty(t, want)

	dir := filepath.Join(root, chanForm, topologyStump)
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	var err error
	for deadline := time.Now().Add(10 * time.Second); err == nil && time.Now().Before(deadline); {
		time.Sleep(20 * idle)
		var again *TopologyTree
		if again, err = OpenTopologyTree(be.Store(), root); err == nil {
			got := again.Edges()
			again.Close()
			require.Equal(t, want, got, "the drawn tree lost its edges and nobody was told")
		}
	}
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, "the drawn tree in "+dir, "the error does not say what cannot be read")

	require.NoError(t, os.Chmod(dir, 0o755))
	again, err := OpenTopologyTree(be.Store(), root)
	require.NoError(t, err)
	defer again.Close()
	require.Equal(t, want, again.Edges())
}
