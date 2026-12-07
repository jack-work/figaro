package figaro

import (
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/livelog/aria"
)

type Projector interface {
	Turns(msgs []message.Message) []aria.Turn

	InquirySegments(m message.Message) []aria.InquirySegment

	Nodes(msgs []message.Message, tails, argPartials map[string]string) (prefix, suffix []livedoc.Node, stable int)

	ResetTools()
	ToolOpened(id string, at int64)
	ToolStarted(id string, at int64)
	ToolFinished(id string, at int64)
}

func (a *Agent) projTurns(msgs []message.Message) []aria.Turn {
	if a.proj == nil {
		return nil
	}
	return a.proj.Turns(msgs)
}

func (a *Agent) projInquirySegments(m message.Message) []aria.InquirySegment {
	if a.proj == nil {
		return nil
	}
	return a.proj.InquirySegments(m)
}

func (a *Agent) projNodes(msgs []message.Message, tails, argPartials map[string]string) (prefix, suffix []livedoc.Node, stable int) {
	if a.proj == nil {
		return nil, nil, 0
	}
	return a.proj.Nodes(msgs, tails, argPartials)
}

func (a *Agent) attachFormDeltas(turns []aria.Turn, entries []arialog.Entry[message.Message]) []aria.Turn {
	fb, ok := a.backend.(formdelta.Backend)
	if !ok || len(turns) == 0 || len(entries) == 0 {
		return turns
	}
	formdelta.Attach(turns, formdelta.PerRecord(fb, a.id, entries))
	return turns
}

func (a *Agent) composeFrom(from uint64) []aria.Turn {
	entries := a.figLog.ReadFrom(from, 0)
	turns := a.projTurns(unwrapMessages(entries))
	fb, ok := a.backend.(formdelta.Backend)
	if !ok || len(turns) == 0 || len(entries) == 0 {
		return turns
	}
	seed := formdelta.Seed{}
	if prev, _ := a.figLog.ReadPage(0, from, 1); len(prev) > 0 {
		seed = formdelta.SeedFrom(prev[len(prev)-1])
	}
	formdelta.Attach(turns, formdelta.PerRecordFrom(fb, a.id, seed, entries))
	return turns
}

func (a *Agent) materializeTurns() []aria.Turn {
	if a.figLog == nil {
		return nil
	}
	entries := a.figLog.Read()
	return a.attachFormDeltas(a.projTurns(unwrapMessages(entries)), entries)
}

func (a *Agent) stampSealDeltas() {
	fb, ok := a.backend.(formdelta.Backend)
	if !ok || a.figLog == nil || a.ariaSrv == nil {
		return
	}
	a.ariaSrv.StampTail(func(tail *aria.Turn, prev []aria.Turn) {
		deltas, ok := a.windowDeltas(fb, priorBoundary(prev))
		if !ok {
			return
		}
		formdelta.AttachOne(tail, deltas)
	})
}

func (a *Agent) openingFormDeltas() map[string]livedoc.FormDelta {
	fb, ok := a.backend.(formdelta.Backend)
	if !ok || a.figLog == nil || a.ariaSrv == nil {
		return nil
	}
	deltas, ok := a.windowDeltas(fb, a.ariaSrv.TailNodeLT())
	if !ok {
		return nil
	}
	var opening aria.Turn
	formdelta.AttachOne(&opening, deltas)
	return opening.FormDeltas
}

func (a *Agent) windowDeltas(fb formdelta.Backend, from uint64) (map[uint64]map[string]livedoc.FormDelta, bool) {
	entries, _ := a.figLog.ReadPage(from, 0, 0)
	if len(entries) == 0 {
		return nil, false
	}
	seed := formdelta.Seed{}
	if entries[0].LT == from {
		seed = formdelta.SeedFrom(entries[0])
		entries = entries[1:]
	}
	if len(entries) == 0 {
		return nil, false
	}
	return formdelta.PerRecordFrom(fb, a.id, seed, entries), true
}

func priorBoundary(prev []aria.Turn) uint64 {
	if len(prev) == 0 {
		return 0
	}
	return aria.PriorBoundaryOf(prev[0])
}
