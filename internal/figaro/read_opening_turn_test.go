package figaro

import (
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/stretchr/testify/require"
)

type readsAfterAppend struct {
	arialog.Log[message.Message]
	read func()
}

func (l readsAfterAppend) Append(e arialog.Entry[message.Message]) (arialog.Entry[message.Message], error) {
	out, err := l.Log.Append(e)
	l.read()
	return out, err
}

// A client drops every later frame of a sealed turn. A read that came between
// the first message of a new figaro and its turn's opening called that turn
// sealed, and the answer never showed.
func TestAReadWhileTheFirstTurnOpensNeverCallsItSealed(t *testing.T) {
	a := gapAgent(t, 0, false)
	var pages []aria.Page
	look := func() { pages = append(pages, a.Read(aria.Anchor{}, 1<<20)) }
	a.figLog = readsAfterAppend{a.figLog, look}
	a.hydrate()
	_, err := a.appendUserPrompt(event{text: "hello"}, false)
	require.NoError(t, err)
	look()
	require.Len(t, pages, 2)
	for i, p := range pages {
		for _, part := range p.Parts {
			require.False(t, part.Sealed, "read %d: %+v", i, part)
		}
	}
	require.Len(t, pages[1].Parts, 1)
	require.Equal(t, "hello", pages[1].Parts[0].Inquiry)
}
