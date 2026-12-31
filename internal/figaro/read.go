package figaro

import (
	"github.com/jack-work/figaro/internal/livelog/aria"
)

func (a *Agent) hydrate() {
	a.hydrateMu.Lock()
	defer a.hydrateMu.Unlock()
	if a.hydrated.Load() {
		return
	}
	defer a.hydrated.Store(true)
	if a.ariaSrv.LastTurn() > 0 || a.ariaSrv.HasOpen() {
		return
	}
	if a.seedTurns != nil && a.figLog != nil {
		if from, ok := a.seedTurns(a.id, a.ariaSrv); ok {
			a.ariaSrv.AppendSealed(a.composeFrom(from))
			return
		}
	}
	a.ariaSrv.AdoptIfEmpty(a.materializeTurns())
}

func (a *Agent) Hydrated() bool { return a.hydrated.Load() }

func (a *Agent) turnCursor() uint64 {
	if last := a.ariaSrv.LastTurn(); last > 0 {
		return last
	}
	return a.tailTurnID()
}

func (a *Agent) Read(at aria.Anchor, budget int) aria.Page {
	a.hydrate()
	out := a.ariaSrv.Read(at, a.settings.ClampPageBudget(budget))
	out.Metrics = a.sessionMetrics()
	return out
}

func (a *Agent) ReadUntil(at, until aria.Anchor, budget int) aria.Page {
	a.hydrate()
	out := a.ariaSrv.ReadUntil(at, until, a.settings.ClampPageBudget(budget))
	out.Metrics = a.sessionMetrics()
	return out
}

func (a *Agent) ReadBefore(at, floor aria.Anchor, budget int) aria.Page {
	a.hydrate()
	out := a.ariaSrv.ReadBefore(at, floor, a.settings.ClampPageBudget(budget))
	out.Metrics = a.sessionMetrics()
	return out
}

func (a *Agent) TurnServer() *aria.Server { return a.ariaSrv }
