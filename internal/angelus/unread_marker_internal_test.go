package angelus

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
)

// openWithUnreadMarker is a store opened while the marker of the node of id,
// which prepare names, cannot be read. aside takes the node out of the store.
func openWithUnreadMarker(t *testing.T, prepare func(b *store.XwalBackend) (id string)) (b *store.XwalBackend, id string, mend, aside func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	root := t.TempDir()
	b, err := store.NewXwalBackend(root, 0)
	require.NoError(t, err)
	id = prepare(b)
	require.NoError(t, b.Close())
	markers, err := filepath.Glob(filepath.Join(root, "ir", "*", ".node"))
	require.NoError(t, err)
	marker := ""
	for _, m := range markers {
		body, err := os.ReadFile(m)
		require.NoError(t, err)
		if strings.Contains(string(body), "trunk="+id+"\n") {
			marker = m
		}
	}
	require.NotEmpty(t, marker)
	require.NoError(t, os.Chmod(marker, 0))
	t.Cleanup(func() { _ = os.Chmod(marker, 0o644) })
	b, err = store.NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	return b, id, func() { require.NoError(t, os.Chmod(marker, 0o644)) }, func() {
		require.NoError(t, os.Rename(filepath.Dir(marker), filepath.Join(t.TempDir(), "aside")))
	}
}

// What is held for a figaro is dropped when it is gone, not while the store
// cannot say.
func TestTheSpoolOfAnUnreadFigaroIsKept(t *testing.T) {
	b, id, _, aside := openWithUnreadMarker(t, func(b *store.XwalBackend) string {
		outfit, err := b.CreateOutfit("o", form.Patch{})
		require.NoError(t, err)
		id, err := b.CreateConversation(outfit)
		require.NoError(t, err)
		return id
	})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{"queued":[{"text":"hello"}]}`), 0o600))
	a := &Angelus{Backend: b, Spool: figaro.NewSpool(dir)}
	hs := &Handlers{h: &handlers{angelus: a}}
	hs.Redeliver(context.Background())
	require.True(t, a.Spool.Holds(id), "the message held for it is lost")
	aside()
	hs.Redeliver(context.Background())
	require.False(t, a.Spool.Holds(id), "control: it is gone")
}
