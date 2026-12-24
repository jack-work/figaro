package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// A form was read once, its store went idle, and the next opening of its
// channel fails for a while (no file handle, an I/O error; here the directory
// is closed to us). The check at the first read is not made again, so the
// replay itself has to notice.
func TestAFormWhoseChannelDoesNotOpenIsAnErrorAndIsWholeAfterwards(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	const idle = 5 * time.Millisecond
	before := HandleIdleForTest()
	SetHandleIdle(idle)
	t.Cleanup(func() { SetHandleIdle(before) })
	root := t.TempDir()
	be, err := NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = be.Close() })

	set := func(key string) message.Patch {
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{key: json.RawMessage(`"kept"`)}, nil)
	}
	outfit, err := be.CreateOutfit("o", message.Patch{})
	require.NoError(t, err)
	id, err := be.CreateConversation(outfit)
	require.NoError(t, err)
	_, err = be.ApplyForm(id, set("first"))
	require.NoError(t, err)

	reopened := func() (form.Snapshot, error) {
		be.EvictIdle(nil, -time.Hour)
		time.Sleep(20 * idle)
		return be.FormState(id)
	}
	whole := func(snap form.Snapshot, err error) bool { return err == nil && snap.Lookup("first") != nil }

	node, ok := be.store.trunks.HeadNode(id)
	require.True(t, ok)
	dir := filepath.Join(root, chanForm, node)
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	snap, err := reopened()
	for deadline := time.Now().Add(10 * time.Second); whole(snap, err) && time.Now().Before(deadline); {
		snap, err = reopened()
	}
	require.ErrorIs(t, err, os.ErrPermission, "the form read as %v", snap)
	be.mu.Lock()
	resident := be.forms[id]
	be.mu.Unlock()
	require.Nil(t, resident, "a form that was not read stays in memory")
	_, err = be.ApplyForm(id, set("second"))
	require.Error(t, err, "a write went on top of a form that was not read")

	require.NoError(t, os.Chmod(dir, 0o755))
	require.Eventually(t, func() bool { return whole(reopened()) }, 10*time.Second, time.Millisecond)
	_, err = be.ApplyForm(id, set("second"))
	require.NoError(t, err)
	snap, err = be.FormState(id)
	require.NoError(t, err)
	require.NotNil(t, snap.Lookup("first"))
	require.NotNil(t, snap.Lookup("second"))
}
