package store

import (
	"context"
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
	require.True(t, whole(be.FormState(id)), "the form stays refused after the shortage")
	_, err = be.ApplyForm(id, set("second"))
	require.NoError(t, err)
	snap, err = be.FormState(id)
	require.NoError(t, err)
	require.NotNil(t, snap.Lookup("first"))
	require.NotNil(t, snap.Lookup("second"))
}

func shutForm(t *testing.T, prepare func(b *XwalBackend) string) (b *XwalBackend, id, key, dir string, open func()) {
	t.Helper()
	return shutChannel(t, chanForm, prepare)
}

// shutChannel is a store opened anew in which one channel of one node does not
// open until open is called. Nothing has asked for it yet. Its directory is
// closed, but of the timeline only the segment files: beside them lies the
// marker of the node. A channel without records of its own has no such file.
func shutChannel(t *testing.T, channel string, prepare func(b *XwalBackend) string) (b *XwalBackend, id, key, dir string, open func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads what is closed to others")
	}
	root := t.TempDir()
	b, err := NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	id = prepare(b)
	key, ok := b.store.trunks.HeadNode(id)
	require.True(t, ok)
	require.NoError(t, b.Close())
	b, err = NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	dir = filepath.Join(root, channel, key)
	closed, readable := []string{dir}, os.FileMode(0o755)
	if channel == chanIR {
		closed, err = filepath.Glob(filepath.Join(dir, "*.jsonl"))
		require.NoError(t, err)
		require.NotEmpty(t, closed)
		readable = 0o644
	}
	mode := func(m os.FileMode) {
		for _, path := range closed {
			require.NoError(t, os.Chmod(path, m))
		}
	}
	mode(0)
	t.Cleanup(func() { mode(readable) })
	return b, id, key, dir, func() { mode(readable) }
}

// The board says what to keep. One failed opening must not read as a board
// that asks for nothing, when the trim right after it can open the channel.
func TestAFormThatCouldNotBeAskedIsNotTrimmed(t *testing.T) {
	b, _, key, dir, open := shutForm(t, func(b *XwalBackend) string {
		id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
		require.NoError(t, err)
		patchBoard(t, b, id, 0, 160)
		setRetention(t, b, id, RetentionNone)
		return id
	})
	floor, skip := b.retentionFloor(key)
	open()
	segments := func() []string {
		segs, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		require.NoError(t, err)
		return segs
	}
	before := segments()
	require.Greater(t, len(before), 2, "control: there is something to trim")
	if !skip {
		_, err := b.store.trunks.RetainBelow(key, chanForm, floor, false)
		require.NoError(t, err)
	}
	require.Equal(t, before, segments())
	require.True(t, skip)
}

// The records are all there, but the state at the head of the last segment does
// not decode, so nobody can say what the board asks for. A trim then takes the
// records the form can still be opened from.
func TestAFormWhoseStateDoesNotDecodeIsNotTrimmed(t *testing.T) {
	root := t.TempDir()
	b, err := NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
	require.NoError(t, err)
	patchBoard(t, b, id, 0, 160)
	want, err := b.FormState(id)
	require.NoError(t, err)
	key, ok := b.store.trunks.HeadNode(id)
	require.True(t, ok)
	require.NoError(t, b.Close())
	require.NoError(t, os.RemoveAll(checkpointDirOf(root, id)))
	dir := filepath.Join(root, chanForm, key)
	spoilLastHeader(t, dir)

	b, err = NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	before, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	require.NoError(t, err)
	require.Greater(t, len(before), 2, "control: there is something to trim")
	_, err = b.RetainForms(context.Background(), false, 0)
	require.NoError(t, err)
	after, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	require.NoError(t, err)
	require.Equal(t, before, after)
	got, err := b.FormState(id)
	require.NoError(t, err)
	require.Equal(t, snapJSON(t, want), snapJSON(t, got))
}

// The scan is the last look before a delete: a role it does not name is taken
// for a role that points at nobody.
func TestARoleThatCannotBeScannedIsAnError(t *testing.T) {
	b, role, _, _, open := shutForm(t, func(b *XwalBackend) string {
		id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{targetAriaKey: json.RawMessage(`"holder"`)}, nil))
		require.NoError(t, err)
		return id
	})
	_, err := b.ScanRoleForms()
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, role)
	open()
	forms, err := b.ScanRoleForms()
	require.NoError(t, err)
	require.Equal(t, "holder", forms[role])
}

// What a child must not take over is read from its parent's board. One failed
// reading must not count as an empty board, when the birth right after it goes
// through. The option is looked at between the two.
func TestAChildIsNotBornOfABoardThatCouldNotBeRead(t *testing.T) {
	conversation := func(b *XwalBackend) string {
		outfit, err := b.CreateOutfit("o", message.Patch{})
		require.NoError(t, err)
		id, err := b.CreateConversation(outfit)
		require.NoError(t, err)
		return id
	}
	unbound := func(b *XwalBackend) string {
		id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
		require.NoError(t, err)
		return id
	}
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mine": json.RawMessage(`1`)}, nil)
	for name, tc := range map[string]struct {
		prepare func(b *XwalBackend) string
		bear    func(b *XwalBackend, parent string, opts ...BirthOption) (string, uint64, error)
	}{
		"a fork": {conversation, func(b *XwalBackend, parent string, opts ...BirthOption) (string, uint64, error) {
			return b.ForkWith(parent, 0, patch, opts...)
		}},
		"a form": {unbound, func(b *XwalBackend, parent string, opts ...BirthOption) (string, uint64, error) {
			return b.CreateForm(parent, patch, opts...)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b, parent, _, _, open := shutForm(t, tc.prepare)
			before := len(b.store.Nodes())
			_, _, err := tc.bear(b, parent, func(*birthSpec) { open() })
			require.ErrorIs(t, err, ErrParentUnreadable)
			require.ErrorIs(t, err, os.ErrPermission)
			require.Len(t, b.store.Nodes(), before, "a refused child was born")

			open()
			_, _, err = tc.bear(b, parent)
			require.NoError(t, err)
			_, _, err = tc.bear(b, "")
			require.NoError(t, err, "a birth under nobody reads no board")
		})
	}
}

// A birth is measured against what the child inherits. One failed opening must
// not read as nothing inherited, when the write right after it goes through.
func TestABirthThatCannotSeeWhatItInheritsIsRefused(t *testing.T) {
	b, id, _, _, open := shutForm(t, func(b *XwalBackend) string {
		outfit, err := b.CreateOutfit("o", message.Patch{})
		require.NoError(t, err)
		id, err := b.CreateConversation(outfit)
		require.NoError(t, err)
		return id
	})
	_, _, _, err := b.store.writeBirth(id, message.Patch{}, birthSpec{lift: func(inherited uint64, patch message.Patch) (message.Patch, error) {
		open()
		t.Errorf("the birth was measured against version %d", inherited)
		return patch, nil
	}})
	require.ErrorIs(t, err, os.ErrPermission)
}
