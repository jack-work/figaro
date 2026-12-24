package xwal

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// shutChannelStore is a store with one trunk of history, opened anew, whose
// named channel cannot be opened until open is called. Heads are never
// unloaded, so nothing but the next asking can end an error.
func shutChannelStore(t *testing.T, channel string) (s *Store, trunk string, open func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	root := t.TempDir()
	opts := testStoreOptions()
	opts.IdleUnload = -1
	opts.Unkeyed = []string{"chalkboard"}
	s, err := OpenStore(root, opts)
	require.NoError(t, err)
	trunk, err = s.SpawnUnderRoot()
	require.NoError(t, err)
	for i := range 4 {
		_, err = s.Append(trunk, "ir", 0, fmt.Appendf(nil, `{"n":%d}`, i), nil)
		require.NoError(t, err)
		_, err = s.Append(trunk, "chalkboard", 0, fmt.Appendf(nil, `{"k%d":"v"}`, i), nil)
		require.NoError(t, err)
	}
	head, ok := s.HeadNode(trunk)
	require.True(t, ok)
	require.NoError(t, s.Close())

	s, err = OpenStore(root, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	dir := filepath.Join(root, channel, fsName(head))
	require.NoError(t, os.Chmod(dir, 0))
	open = func() { require.NoError(t, os.Chmod(dir, 0o755)) }
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return s, trunk, open
}

func TestAChannelThatFailedToOpenIsAskedAgain(t *testing.T) {
	s, trunk, open := shutChannelStore(t, "chalkboard")
	x, err := s.Head(trunk)
	require.NoError(t, err)
	defer x.Close()
	require.ErrorIs(t, x.OpenChannel("chalkboard"), os.ErrPermission)
	open()
	require.NoError(t, x.OpenChannel("chalkboard"))
	_, last, ok := x.ChannelBounds("chalkboard")
	require.True(t, ok)
	require.NotZero(t, last)
}
