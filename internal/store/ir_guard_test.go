package store

import (
	"testing"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
)

func guardAria(t *testing.T) (arialog.Log[message.Message], *XwalBackend, string) {
	t.Helper()
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	outfit, err := be.CreateOutfit("guard", message.Patch{})
	require.NoError(t, err)
	id, err := be.CreateConversation(outfit)
	require.NoError(t, err)
	log, err := be.OpenFigIR(id)
	require.NoError(t, err)
	return log, be, id
}

func invoke(id, name string) message.Message {
	return message.Message{Role: message.RoleOutput, Content: []message.Content{
		{Type: message.ContentToolInvoke, ToolCallID: id, ToolName: name},
	}}
}

func result(id, name, text string) message.Message {
	return message.Message{Role: message.RoleInput, Content: []message.Content{
		message.ToolResultContent(id, name, text, false),
	}}
}

func prose(text string) message.Message {
	return message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent(text)}}
}

// openInvokes reports invoke ids with no later result: the property every
// provider needs and the one the guard exists to keep.
func openInvokes(rows []arialog.Entry[message.Message]) []string {
	answered := map[string]bool{}
	var order []string
	seen := map[string]bool{}
	for _, e := range rows {
		for _, c := range e.Payload.Content {
			switch c.Type {
			case message.ContentToolInvoke:
				if !seen[c.ToolCallID] {
					order = append(order, c.ToolCallID)
					seen[c.ToolCallID] = true
				}
			case message.ContentToolResult:
				answered[c.ToolCallID] = true
			}
		}
	}
	var open []string
	for _, id := range order {
		if !answered[id] {
			open = append(open, id)
		}
	}
	return open
}

// A message arriving while a call is open closes the call first, so the
// history never carries an invoke without its result.
func TestGuardClosesAnOpenCallWhenAMessageArrives(t *testing.T) {
	log, _, _ := guardAria(t)
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: prose("never mind, do something else")})
	require.NoError(t, err)

	rows := log.Read()
	require.Empty(t, openInvokes(rows), "an invoke was left open")
	var closed bool
	for _, e := range rows {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == "t1" {
				require.True(t, c.IsError, "the closing result must be an error")
				closed = true
			}
		}
	}
	require.True(t, closed, "no closing result was written")
}

// A partial result set is COMPLETED IN THE SAME MESSAGE: a provider wants the
// results immediately after the call, so a second record would be too late.
func TestGuardCompletesAPartialResultSetInPlace(t *testing.T) {
	log, _, _ := guardAria(t)
	two := message.Message{Role: message.RoleOutput, Content: []message.Content{
		{Type: message.ContentToolInvoke, ToolCallID: "a", ToolName: "read"},
		{Type: message.ContentToolInvoke, ToolCallID: "b", ToolName: "write"},
	}}
	_, err := log.Append(arialog.Entry[message.Message]{Payload: two})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: result("a", "read", "ok")})
	require.NoError(t, err)

	rows := log.Read()
	require.Empty(t, openInvokes(rows))
	last := rows[len(rows)-1].Payload
	ids := map[string]bool{}
	for _, c := range last.Content {
		if c.Type == message.ContentToolResult {
			ids[c.ToolCallID] = true
		}
	}
	require.True(t, ids["a"] && ids["b"], "both results must ride in ONE message, got %v", ids)
}

// A result for a call that is no longer open must not fail the write and must
// not reach the wire unmatched: it becomes a system note the model can read.
func TestGuardTurnsALateResultIntoASystemNote(t *testing.T) {
	log, _, _ := guardAria(t)
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: prose("stop")})
	require.NoError(t, err)

	// The tool finally answers, long after the guard closed it.
	_, err = log.Append(arialog.Entry[message.Message]{Payload: result("t1", "bash", "the output nobody waited for")})
	require.NoError(t, err, "a late result must not fail the write")

	rows := log.Read()
	var notes int
	for _, e := range rows {
		if e.Payload.Role == message.RoleSystem {
			for _, c := range e.Payload.Content {
				if c.Type == message.ContentProse {
					require.Contains(t, c.Text, "the output nobody waited for", "the note must carry the output")
					notes++
				}
			}
		}
	}
	require.Equal(t, 1, notes, "want exactly one system note for the late result")

	// And no second result block for t1 reached the history.
	var t1results int
	for _, e := range rows {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == "t1" {
				t1results++
			}
		}
	}
	require.Equal(t, 1, t1results, "the late block must not be written as a tool result")
}

// The ordinary path is untouched: a result that answers an open call is written
// as it stands, with nothing added.
func TestGuardLeavesAWellFormedExchangeAlone(t *testing.T) {
	log, _, _ := guardAria(t)
	base := len(log.Read()) // genesis and the birth record
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: result("t1", "bash", "ok")})
	require.NoError(t, err)

	rows := log.Read()
	require.Len(t, rows, base+2, "the guard wrote a record of its own into a well-formed exchange")
	last := rows[len(rows)-1].Payload
	require.Len(t, last.Content, 1)
	require.False(t, last.Content[0].IsError)
}

// A FORK TAKEN MID-TOOL-CALL heals on its own next write. The child inherits an
// invoke with no result; the guard closes it before the child's first message,
// which is the case that reaches a provider as a hard error otherwise.
func TestGuardHealsAForkTakenMidToolCall(t *testing.T) {
	log, be, id := guardAria(t)
	_, err := log.Append(arialog.Entry[message.Message]{Payload: prose("hello")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)

	_, alt, err := be.Fork(id)
	require.NoError(t, err)
	childLog, err := be.OpenFigIR(alt)
	require.NoError(t, err)

	require.NotEmpty(t, openInvokes(childLog.Read()), "fixture: the child must inherit an open call")

	_, err = childLog.Append(arialog.Entry[message.Message]{Payload: prose("carry on")})
	require.NoError(t, err)
	require.Empty(t, openInvokes(childLog.Read()), "the fork's inherited call was never closed")
}

// Ceremonial messages do not close a call: they are structure, not a turn, and
// closing on one would end a live tool call because a fork marker was written.
func TestGuardIgnoresCeremonialMessages(t *testing.T) {
	log, _, _ := guardAria(t)
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleGenesis}})
	require.NoError(t, err)
	require.NotEmpty(t, openInvokes(log.Read()), "a ceremonial record closed a live tool call")

	_, err = log.Append(arialog.Entry[message.Message]{Payload: result("t1", "bash", "ok")})
	require.NoError(t, err)
	require.Empty(t, openInvokes(log.Read()))
}

// The interrupt path closes in flight calls BEFORE the turn ends, so a fork or
// a read taken between the interrupt and the next message sees a well-formed
// history rather than one waiting to be healed.
func TestGuardClosesOnDemandForTheInterruptPath(t *testing.T) {
	log, _, _ := guardAria(t)
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)

	closer, ok := log.(interface{ CloseOpenToolCalls() (int, error) })
	require.True(t, ok, "the IR log must offer the interrupt path a way to close")

	n, err := closer.CloseOpenToolCalls()
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Empty(t, openInvokes(log.Read()), "the call was not closed")

	// Idempotent: a second interrupt closes nothing and writes nothing.
	before := len(log.Read())
	n, err = closer.CloseOpenToolCalls()
	require.NoError(t, err)
	require.Zero(t, n)
	require.Len(t, log.Read(), before, "a second close wrote a record")
}

// An ephemeral aria has no backend and goes through the same guard.
func TestEphemeralLogGetsTheSameInvariant(t *testing.T) {
	log := GuardIR(arialog.NewMemLog[message.Message]())
	_, err := log.Append(arialog.Entry[message.Message]{Payload: invoke("t1", "bash")})
	require.NoError(t, err)
	_, err = log.Append(arialog.Entry[message.Message]{Payload: prose("changed my mind")})
	require.NoError(t, err)
	require.Empty(t, openInvokes(log.Read()), "an ephemeral aria kept a dangling invoke")
}
