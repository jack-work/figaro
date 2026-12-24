package wire

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/store"
)

func TestAStartRefusedForItsDrawnTreeNamesTheWayOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	const idle = 5 * time.Millisecond
	before := store.HandleIdleForTest()
	store.SetHandleIdle(idle)
	t.Cleanup(func() { store.SetHandleIdle(before) })
	root := t.TempDir()
	be, err := store.NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = be.Close() })
	require.NoError(t, Install(be.Store(), root, Capabilities{Trunks: true}))

	dir := filepath.Join(root, "form", "@topology")
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	for deadline := time.Now().Add(10 * time.Second); err == nil && time.Now().Before(deadline); {
		time.Sleep(20 * idle)
		err = Install(be.Store(), root, Capabilities{Trunks: true})
	}
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, "the drawn tree in "+dir)
	require.ErrorContains(t, err, "trunks = false in config.toml")
	require.ErrorContains(t, err, "kill -r, gc and lifetimes then follow the stored tree", "an owner who takes the way out is not told what it costs")
	require.NoError(t, Install(be.Store(), root, Capabilities{}), "the way out does not open")
}
