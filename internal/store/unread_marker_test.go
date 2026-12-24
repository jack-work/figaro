package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
)

// unreadMarkerBackend is a store opened while the marker of the node of id,
// which prepare names, cannot be read.
func unreadMarkerBackend(t *testing.T, prepare func(b *XwalBackend) (id string)) (b *XwalBackend, id, marker string, mend func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	root := t.TempDir()
	b, err := NewXwalBackend(root, 0)
	require.NoError(t, err)
	id = prepare(b)
	node, ok := b.store.trunks.HeadNode(id)
	require.True(t, ok)
	require.NoError(t, b.Close())
	marker = filepath.Join(root, chanIR, node, ".node")
	require.NoError(t, os.Chmod(marker, 0))
	mend = func() { require.NoError(t, os.Chmod(marker, 0o644)) }
	t.Cleanup(func() { _ = os.Chmod(marker, 0o644) })
	b, err = NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	return b, id, marker, mend
}

// The delete of a figaro whose fork cannot be read is refused before anything
// is written: no tombstone, no mark, no figaro cut free.
func TestADeleteIsRefusedBeforeItsTombstoneWhileAMarkerCannotBeRead(t *testing.T) {
	var parent string
	b, child, marker, mend := unreadMarkerBackend(t, func(b *XwalBackend) string {
		outfit, err := b.CreateOutfit("o", message.Patch{})
		require.NoError(t, err)
		parent, err = b.CreateConversation(outfit)
		require.NoError(t, err)
		_, err = b.ApplyForm(parent, setPatch(map[string]string{"mantra": "said by the parent"}))
		require.NoError(t, err)
		child, _, err := b.ForkWith(parent, 0, setPatch(map[string]string{"name": "the child"}))
		require.NoError(t, err)
		return child
	})
	h := hierarchy.New(b.HierarchyEngine(), hierarchytest.Open{})
	for name, remove := range map[string]func() error{
		"through the hierarchy": func() error {
			_, err := h.Apply(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Kill, Node: parent, Recursive: true})
			return err
		},
		"at the store":     func() error { return b.HierarchyEngine().Remove(parent, true, nil, nil, 0) },
		"when it has left": func() error { return leaveWithout(b, parent) },
	} {
		err := remove()
		require.ErrorIs(t, err, ErrUnreadMarker, name)
		require.ErrorContains(t, err, filepath.Dir(marker), name)
		require.False(t, b.Buried(parent), "%s: a refused delete buried it", name)
	}
	_, _, err := b.RetainFormsCounted(context.Background(), false, 0)
	require.ErrorIs(t, err, ErrUnreadMarker)

	_, err = b.ApplyForm(parent, setPatch(map[string]string{"mantra": "still written"}))
	require.NoError(t, err)
	newborn, _, err := b.ForkWith(parent, 0, setPatch(map[string]string{"name": "a newborn"}))
	require.NoError(t, err)
	require.NoError(t, b.HierarchyEngine().Remove(newborn, false, nil, nil, 0), "a birth cannot be taken back")

	mend()
	gone, err := b.Vanished(child)
	require.NoError(t, err)
	require.False(t, gone)
	snap, err := b.FormState(child)
	require.NoError(t, err)
	require.Equal(t, "said by the parent", *snap.Lookup("mantra"))
}

func leaveWithout(b *XwalBackend, id string) error {
	node, _ := b.store.trunks.HeadNode(id)
	return b.RemoveMoved(xwal.Component{Main: chanIR, Nodes: []xwal.ComponentNode{{Key: node, Kind: "conversation", Trunk: id}}}, "0123abcd", nil)
}

// The role index is filled once. A role whose marker is read later joins it.
func TestARoleWhoseMarkerIsReadLaterIsKnown(t *testing.T) {
	b, role, _, mend := unreadMarkerBackend(t, func(b *XwalBackend) string {
		role, _, err := b.CreateForm("", setPatch(map[string]string{targetAriaKey: "holder"}))
		require.NoError(t, err)
		return role
	})
	b.SeedRoles(context.Background(), 0)
	forms, ready := b.RoleForms()
	require.True(t, ready)
	require.Empty(t, forms)
	mend()
	gone, err := b.Vanished(role)
	require.NoError(t, err)
	require.False(t, gone)
	forms, _ = b.RoleForms()
	require.Equal(t, map[string]string{role: "holder"}, forms)
}

// Where a figaro is drawn stands only in the drawn tree. The cleaning of that
// tree drops the places of those that are gone, not of one it cannot read.
func TestTheCleaningOfTheTreeKeepsThePlaceOfAnUnreadFigaro(t *testing.T) {
	treeOf := func(b *XwalBackend) *TopologyTree {
		tree, err := OpenTopologyTree(b.Store(), b.root)
		require.NoError(t, err)
		b.Store().SetTree(tree)
		return tree
	}
	var under string
	b, id, _, mend := unreadMarkerBackend(t, func(b *XwalBackend) string {
		tree := treeOf(b)
		f, _, err := b.CreateForm("", setPatch(map[string]string{"name": "default"}))
		require.NoError(t, err)
		under, _, err = b.ForkWith(f, 0, setPatch(map[string]string{"name": "under"}))
		require.NoError(t, err)
		id, _, err := b.ForkWith(f, 0, setPatch(map[string]string{"name": "drawn"}))
		require.NoError(t, err)
		require.NoError(t, tree.Write(map[string]string{id: under}, nil))
		return id
	})
	tree := treeOf(b)
	require.NoError(t, tree.Write(map[string]string{"nobody": under}, nil))
	stale, err := b.CleanTopology(false)
	require.NoError(t, err)
	require.Empty(t, stale)
	require.Equal(t, under, tree.Edges()[id])
	require.True(t, b.TopologyDirty(), "it is not tried again")

	mend()
	stale, err = b.CleanTopology(false)
	require.NoError(t, err)
	require.Len(t, stale, 1, "control: what is gone is dropped")
	require.Equal(t, "nobody", stale[0].ID)
	require.Equal(t, under, tree.Edges()[id])
}
