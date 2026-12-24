package store

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/figwal/segment"
)

// The state at the head of a form's last segment stands for every record
// before it. When it does not decode, a form that kept those records is
// replayed whole, and one that dropped them has nothing to start from.
func TestAFormWithoutItsStartOpensOnlyFromAllItsRecords(t *testing.T) {
	board := func(t *testing.T, b *XwalBackend, parent string, n int) string {
		id, _, err := b.CreateForm(parent, form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
		require.NoError(t, err)
		patchBoard(t, b, id, 0, n)
		b.store.FlushSyncs()
		return id
	}
	trim := func(t *testing.T, b *XwalBackend) {
		done, err := b.RetainForms(context.Background(), false, 0)
		require.NoError(t, err)
		require.Len(t, done, 1)
	}
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, b *XwalBackend) string
		refused bool
	}{
		"every record is kept": {arrange: func(t *testing.T, b *XwalBackend) string {
			return board(t, b, "", 160)
		}},
		"the records before are gone": {refused: true, arrange: func(t *testing.T, b *XwalBackend) string {
			id := board(t, b, "", 160)
			trim(t, b)
			return id
		}},
		"the records before are gone, a detached form": {refused: true, arrange: func(t *testing.T, b *XwalBackend) string {
			id := board(t, b, "", 160)
			node, ok := b.store.trunks.HeadNode(id)
			require.True(t, ok)
			require.NoError(t, b.store.trunks.Detach(node))
			trim(t, b)
			return id
		}},
		"the records gone are its parent's": {refused: true, arrange: func(t *testing.T, b *XwalBackend) string {
			parent := board(t, b, "", 160)
			id := board(t, b, parent, 0)
			trim(t, b)
			return id
		}},
		"its parent lost only records above the fork": {arrange: func(t *testing.T, b *XwalBackend) string {
			parent := board(t, b, "", 5)
			id := board(t, b, parent, 0)
			patchBoard(t, b, parent, 5, 160)
			trim(t, b)
			return id
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b, err := NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			id := tc.arrange(t, b)
			want, err := b.FormState(id)
			require.NoError(t, err)
			node, ok := b.store.trunks.HeadNode(id)
			require.True(t, ok)
			require.NoError(t, b.Close())
			require.NoError(t, os.RemoveAll(checkpointDirOf(root, id)))
			spoilLastHeader(t, filepath.Join(root, chanForm, node))

			b, err = NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			defer b.Close()
			_, baseErr := (&xwalFormLog{backend: b, ariaID: id}).readBase()
			require.ErrorContains(t, baseErr, "form watermark seqs", "control: the start cannot be read")
			got, err := b.FormState(id)
			if tc.refused {
				require.ErrorIs(t, err, errFormStartLost)
				require.ErrorIs(t, err, disk.ErrCompacted, "a fork of it asks for this one")
				require.ErrorContains(t, err, "form watermark seqs", "the refusal does not say why")
				return
			}
			require.NoError(t, err)
			require.Equal(t, snapJSON(t, want), snapJSON(t, got))
		})
	}
}

// The scan of the roles starts where the form does. Without that start it
// must not answer from the records that are left.
func TestARoleWithoutItsStartIsNotScannedAsNoRole(t *testing.T) {
	for name, trimmed := range map[string]bool{"every record is kept": false, "the records before are gone": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b, err := NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{targetAriaKey: json.RawMessage(`"holder"`)}, nil))
			require.NoError(t, err)
			patchBoard(t, b, role, 0, 160)
			if trimmed {
				done, err := b.RetainForms(context.Background(), false, 0)
				require.NoError(t, err)
				require.Len(t, done, 1)
			}
			node, ok := b.store.trunks.HeadNode(role)
			require.True(t, ok)
			require.NoError(t, b.Close())
			require.NoError(t, os.RemoveAll(checkpointDirOf(root, role)))
			spoilLastHeader(t, filepath.Join(root, chanForm, node))

			b, err = NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			defer b.Close()
			forms, err := b.ScanRoleForms()
			if trimmed {
				require.ErrorIs(t, err, errFormStartLost)
				require.ErrorContains(t, err, role)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "holder", forms[role])
		})
	}
}

// A form without its start is refused for good, and so is every scan of the
// roles while it is there. Removing it has to work without reading it.
func TestAFormWithoutItsStartCanBeRemoved(t *testing.T) {
	root := t.TempDir()
	b, err := NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	seed := form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil)
	id, _, err := b.CreateForm("", seed)
	require.NoError(t, err)
	patchBoard(t, b, id, 0, 160)
	done, err := b.RetainForms(context.Background(), false, 0)
	require.NoError(t, err)
	require.Len(t, done, 1)
	role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{targetAriaKey: json.RawMessage(`"holder"`)}, nil))
	require.NoError(t, err)
	node, ok := b.store.trunks.HeadNode(id)
	require.True(t, ok)
	require.NoError(t, b.Close())
	require.NoError(t, os.RemoveAll(checkpointDirOf(root, id)))
	spoilLastHeader(t, filepath.Join(root, chanForm, node))

	b, err = NewXwalBackend(root, 64<<10)
	require.NoError(t, err)
	defer b.Close()
	_, err = b.ScanRoleForms()
	require.ErrorIs(t, err, errFormStartLost, "control: it stops the scan")
	require.NoError(t, b.Remove(id, false))
	forms, err := b.ScanRoleForms()
	require.NoError(t, err)
	require.Equal(t, map[string]string{role: "holder"}, forms)
}

// A fork takes its first state from its parent by reference. When that cannot
// be had, it is refused like one whose own start is lost, never opened as a
// form that begins with its own records.
func TestAForkWhoseParentDoesNotReadDoesNotOpen(t *testing.T) {
	for name, trimmed := range map[string]bool{"the parent kept its records": false, "the parent dropped them": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b, err := NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			parent := newBoardForm(t, b)
			patchBoard(t, b, parent, 0, 160)
			b.store.FlushSyncs()
			child, _, err := b.CreateForm(parent, setPatch(map[string]string{"mine": "1"}))
			require.NoError(t, err)
			b.store.FlushSyncs()
			if trimmed {
				done, err := b.RetainForms(context.Background(), false, 0)
				require.NoError(t, err)
				require.Len(t, done, 1)
			}
			want, err := b.FormState(child)
			require.NoError(t, err)
			up, ok := b.store.trunks.HeadNode(parent)
			require.True(t, ok)
			down, ok := b.store.trunks.HeadNode(child)
			require.True(t, ok)
			require.NoError(t, b.Close())
			require.FileExists(t, filepath.Join(root, chanForm, down, ".inherits"), "control: it inherits by reference")
			for _, id := range []string{parent, child} {
				require.NoError(t, os.RemoveAll(checkpointDirOf(root, id)))
			}
			spoilLastHeader(t, filepath.Join(root, chanForm, up))

			b, err = NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			defer b.Close()
			got, err := b.FormState(child)
			if trimmed {
				require.ErrorIs(t, err, errFormStartLost)
				return
			}
			require.NoError(t, err)
			require.Equal(t, snapJSON(t, want), snapJSON(t, got))
		})
	}
}

// How long a form keeps its records follows from what it says and from who
// studies it. Whatever was dropped, the form opens from the state that stands
// for it, and is refused only when that state is lost.
func TestAFormTrimmedByItsHistoryOpensFromItsStart(t *testing.T) {
	for name, tc := range map[string]struct {
		history          string
		studied, deleted bool
	}{
		"what is studied, by nobody":   {history: form.HistoryStudied},
		"what is studied, by somebody": {history: form.HistoryStudied, studied: true},
		"the last ten":                 {history: "last:10"},
		"deleted and still studied":    {studied: true, deleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b, err := NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			id := newBoardForm(t, b)
			if tc.history != "" {
				setHistory(t, b, id, tc.history)
			}
			patchBoard(t, b, id, 0, 160)
			if tc.studied {
				_, err := b.StudyForm(newWatchers(t, b, 1)[0], id, nil)
				require.NoError(t, err)
			}
			want, err := b.FormState(id)
			require.NoError(t, err)
			if tc.deleted {
				require.NoError(t, b.Remove(id, false))
				require.True(t, b.IsHusk(id))
			}
			b.store.FlushSyncs()
			done, err := b.RetainForms(context.Background(), false, 0)
			require.NoError(t, err)
			require.Len(t, done, 1)
			require.NotZero(t, done[0].Dropped)
			node, ok := b.store.trunks.HeadNode(id)
			require.True(t, ok)
			require.NoError(t, b.Close())
			require.NoError(t, os.RemoveAll(checkpointDirOf(root, id)))

			b, err = NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			f, err := b.form(id)
			require.NoError(t, err)
			for k := range want.All() {
				if !form.HarnessKey(k) {
					require.True(t, f.Read().Snapshot.Has(k), k)
				}
			}
			require.NoError(t, b.Close())
			spoilLastHeader(t, filepath.Join(root, chanForm, node))

			b, err = NewXwalBackend(root, 64<<10)
			require.NoError(t, err)
			defer b.Close()
			_, err = b.form(id)
			require.ErrorIs(t, err, errFormStartLost)
			require.ErrorIs(t, err, disk.ErrCompacted)
		})
	}
}

// spoilLastHeader leaves the last segment with a state that does not decode. A
// fork that takes its first one from its parent by reference has it of its own
// from then on.
func spoilLastHeader(t *testing.T, dir string) {
	t.Helper()
	segs, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, segs)
	last := slices.Max(segs)
	if err := os.Remove(filepath.Join(dir, ".inherits")); err != nil {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	raw, err := os.ReadFile(last)
	require.NoError(t, err)
	header, rest, ok := bytes.Cut(raw, []byte("\n"))
	require.True(t, ok)
	var frame struct {
		Idx uint64 `json:"_idx"`
	}
	require.NoError(t, json.Unmarshal(header, &frame))
	spoiled, err := segment.JSONLCodec{}.Frame(frame.Idx, []byte(`{"`+watermarkKeys[0]+`":5}`))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(last, append(spoiled, rest...), 0o644))
}
