package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

// opensWhenRead is a conversation that cannot be read the first time it is
// asked and can right after.
type opensWhenRead struct {
	arialog.Log[message.Message]
	open func()
}

func (l opensWhenRead) TailSnapshot(n int) []arialog.Entry[message.Message] {
	defer l.open()
	return arialog.TailSnapshot(l.Log, n)
}

func (l opensWhenRead) Read() []arialog.Entry[message.Message] {
	defer l.open()
	return l.Log.Read()
}

// A tool's result is put beside the call it answers, which is looked up in the
// log. A failure to read must not count as no call waiting: the result then
// lost its place for good, and the record its turn.
func TestAResultIsNotWrittenBesideACallThatCouldNotBeRead(t *testing.T) {
	call := message.Message{Role: message.RoleOutput, Content: []message.Content{
		{Type: message.ContentToolInvoke, ToolCallID: "c1", ToolName: "bash"},
	}}
	result := message.Message{Role: message.RoleInput, Content: []message.Content{
		message.ToolResultContent("c1", "bash", "done", false),
	}}
	shut := func(t *testing.T) (*XwalBackend, string, *figIRLog, func()) {
		b, id, _, _, open := shutChannel(t, chanIR, func(b *XwalBackend) string {
			outfit, err := b.CreateOutfit("o", message.Patch{})
			require.NoError(t, err)
			id, err := b.CreateConversation(outfit)
			require.NoError(t, err)
			lg, err := b.OpenFigIR(id)
			require.NoError(t, err)
			for _, text := range []string{"one", "two"} {
				_, err = lg.Append(arialog.Entry[message.Message]{Payload: message.Message{
					Role: message.RoleInput, Content: []message.Content{message.TextContent(text)},
				}})
				require.NoError(t, err)
			}
			_, err = lg.Append(arialog.Entry[message.Message]{Payload: call})
			require.NoError(t, err)
			return id
		})
		inner := opensWhenRead{Log: newXwalLog[message.Message](b.store, id, chanIR, true), open: open}
		return b, id, &figIRLog{Log: inner, backend: b, ariaID: id}, open
	}
	history := func(t *testing.T, b *XwalBackend, id string) []arialog.Entry[message.Message] {
		lg, err := b.OpenFigIR(id)
		require.NoError(t, err)
		return lg.Read()
	}

	t.Run("a result", func(t *testing.T) {
		b, id, lg, open := shut(t)
		_, err := lg.Append(arialog.Entry[message.Message]{Payload: result})
		require.ErrorIs(t, err, os.ErrPermission)
		open()
		before := history(t, b, id)
		require.Len(t, assistantInvokes(before[len(before)-1].Payload), 1, "something was written")

		_, err = lg.Append(arialog.Entry[message.Message]{Payload: result})
		require.NoError(t, err)
		after := history(t, b, id)
		require.Len(t, after, len(before)+1)
		last := after[len(after)-1].Payload
		require.Len(t, last.Content, 1)
		require.Equal(t, message.ContentToolResult, last.Content[0].Type)
		require.Equal(t, "c1", last.Content[0].ToolCallID)
		require.Equal(t, before[len(before)-1].Payload.TurnID, last.TurnID)
		require.EqualValues(t, 2, last.TurnID)
	})
	t.Run("the closing of a call", func(t *testing.T) {
		_, _, lg, open := shut(t)
		_, err := lg.CloseOpenToolCalls()
		require.ErrorIs(t, err, os.ErrPermission)
		open()
		n, err := lg.CloseOpenToolCalls()
		require.NoError(t, err)
		require.Equal(t, 1, n)
	})
	t.Run("the repair of a history", func(t *testing.T) {
		b, id, lg, open := shut(t)
		b.mu.Lock()
		b.open[id] = &ariaHandle{ir: newTreeLog[message.Message](lg.Log, id, b.irCache, irEntrySize, irKey[message.Message], nil), trans: map[string]*treeLog[[]json.RawMessage]{}}
		b.mu.Unlock()
		_, err := b.UnmatchedToolCalls(id)
		require.ErrorIs(t, err, os.ErrPermission)
		_, err = b.RepairToolCalls(id)
		require.ErrorIs(t, err, os.ErrPermission)
		open()
		n, err := b.RepairToolCalls(id)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	})
}

// The upgrade that takes the librettos out asks every conversation what its
// figaro was shown. One that cannot be read must not count as one that was
// shown nothing: the step is recorded as done and never asks again.
func TestAConversationThatCannotBeReadWasNotShownNothing(t *testing.T) {
	b, id, _, _, open := shutChannel(t, chanIR, func(b *XwalBackend) string {
		id := newWatchers(t, b, 1)[0]
		stampLegacy(t, b, id, map[string]uint64{legacyCursorPrefix + "gone": 1})
		return id
	})
	_, err := b.materializeLegacyAria(id)
	require.ErrorIs(t, err, os.ErrPermission)
	require.True(t, b.holdsLegacyStamps(), "nobody was shown anything, says a store that could not read it")
	open()
	rep, err := b.materializeLegacyAria(id)
	require.NoError(t, err)
	require.Equal(t, 1, rep.StampsDropped, "control: it was shown something")
	require.True(t, b.holdsLegacyStamps())
}

// Only the newest segment is opened with the channel, the others when they are
// first read. One that does not open then is an error too, not some records
// less.
func TestAConversationWithASegmentThatDoesNotOpenWasNotShownLess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	root := t.TempDir()
	b, err := NewXwalBackend(root, legacySegment)
	require.NoError(t, err)
	id := newWatchers(t, b, 1)[0]
	stampLegacy(t, b, id, map[string]uint64{legacyCursorPrefix + "gone": 1})
	for range 40 {
		payload, err := json.Marshal(message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent(strings.Repeat("x", 400))}})
		require.NoError(t, err)
		_, _, _, err = b.store.trunks.AppendCursors(id, payload, nil, nil)
		require.NoError(t, err)
	}
	node, ok := b.store.trunks.HeadNode(id)
	require.True(t, ok)
	require.NoError(t, b.Close())
	b, err = NewXwalBackend(root, legacySegment)
	require.NoError(t, err)
	defer b.Close()
	segs, err := filepath.Glob(filepath.Join(root, chanIR, node, "*.jsonl"))
	require.NoError(t, err)
	require.Greater(t, len(segs), 1, "control: one segment alone")
	oldest := slices.Min(segs)
	require.NoError(t, os.Chmod(oldest, 0))
	t.Cleanup(func() { _ = os.Chmod(oldest, 0o644) })

	_, err = b.materializeLegacyAria(id)
	require.ErrorIs(t, err, os.ErrPermission)
	require.NoError(t, os.Chmod(oldest, 0o644))
	rep, err := b.materializeLegacyAria(id)
	require.NoError(t, err)
	require.Equal(t, 1, rep.StampsDropped)
}

// Each record says which version of the form it was written under, and a fork
// at the record is born with that one. A form that cannot be asked must not
// leave a record that says nothing.
func TestARecordIsNotWrittenWithoutTheVersionOfItsForm(t *testing.T) {
	b, id, _, _, open := shutForm(t, func(b *XwalBackend) string {
		outfit, err := b.CreateOutfit("o", message.Patch{})
		require.NoError(t, err)
		id, err := b.CreateConversation(outfit)
		require.NoError(t, err)
		return id
	})
	ir := newXwalLog[message.Message](b.store, id, chanIR, true)
	lg := &figIRLog{Log: ir, backend: b, ariaID: id}
	said := arialog.Entry[message.Message]{Payload: message.Message{
		Role: message.RoleInput, Content: []message.Content{message.TextContent("one")},
	}}
	before := ir.Len()
	require.NotZero(t, before)
	_, err := lg.Append(said)
	require.ErrorIs(t, err, os.ErrPermission)
	require.Equal(t, before, ir.Len(), "something was written")

	open()
	stamped, err := lg.Append(said)
	require.NoError(t, err)
	require.NotZero(t, stamped.FormChannelVersion)
	tail, ok := ir.PeekTail()
	require.True(t, ok)
	require.Equal(t, stamped.FormChannelVersion, tail.FormChannelVersion)
}
