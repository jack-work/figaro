package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type RowsLostError struct {
	Provider string
	Channel  string
	FigaroLT uint64
}

func (e *RowsLostError) Error() string {
	return fmt.Sprintf("%s: a translation row after %d is gone and catch-up did not bring it back", e.Provider, e.FigaroLT)
}

const mostRowAttempts = 3

type rowsAttemptKey struct{}

type rowsAttempt struct {
	aria    string
	rebuild bool
	cleared bool
	lost    context.CancelCauseFunc
	started atomic.Bool
	bodies  sync.WaitGroup
}

func attemptOf(ctx context.Context) *rowsAttempt {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(rowsAttemptKey{}).(*rowsAttempt)
	return a
}

func SendWhole(ctx context.Context, ariaID string, bus Bus, send func(context.Context, Bus) error) error {
	last := false
	for n := 1; ; n++ {
		last = last || n == mostRowAttempts
		a := &rowsAttempt{aria: ariaID, rebuild: last}
		heard := &WatchBus{Bus: bus}
		lost, err := a.run(ctx, heard, send)
		var refused *ThinkingRefused
		if lost == nil && !errors.As(err, &refused) {
			return err
		}
		pinned := SingleAttempt(ctx) && a.started.Load()
		again := !last && !heard.Spoke() && !pinned
		if refused != nil && !a.cleared {
			owedRebuilds.remember(ariaID, refused.Channel, rowsRefused)
		}
		if again {
			a.bodies.Wait()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if refused != nil {
			refusals := thinkingRefusals.add(ariaID)
			if !again || a.cleared {
				slog.Error("the turn fails: the provider refused the earlier thinking of the figaro",
					"aria", ariaID, "refusals", refusals, "attempts", n, "err", err)
				return fmt.Errorf("%w; %s", err, refusedAdvice(a.cleared))
			}
			slog.Warn("the provider refused the earlier thinking of the figaro; asking again without it",
				"aria", ariaID, "refusals", refusals, "attempt", n, "err", err)
			last = true
			continue
		}
		if !again {
			if pinned && !a.rebuild {
				owedRebuilds.remember(ariaID, lost.Channel, rowsUnread)
			}
			slog.Error("the turn fails: its request would lack a translation row",
				"aria", ariaID, "provider", lost.Provider, "after_figaro_lt", lost.FigaroLT, "attempts", n)
			return lost
		}
		slog.Warn("a translation row went missing while the request was read; asking again",
			"aria", ariaID, "provider", lost.Provider, "after_figaro_lt", lost.FigaroLT, "attempt", n)
	}
}

func (a *rowsAttempt) run(ctx context.Context, bus Bus, send func(context.Context, Bus) error) (*RowsLostError, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	a.lost = cancel
	err := send(context.WithValue(ctx, rowsAttemptKey{}, a), bus)
	return lostRow(ctx, err), err
}

func lostRow(ctx context.Context, err error) *RowsLostError {
	var lost, seen *RowsLostError
	if !errors.As(context.Cause(ctx), &lost) {
		return nil
	}
	if err == nil || errors.As(err, &seen) || errors.Is(err, context.Canceled) {
		return lost
	}
	return nil
}

func RequestRows(cfg CatchUpConfig) (RowSeq, error) {
	if _, err := CatchUp(cfg); err != nil {
		return nil, err
	}
	tail, ok := cfg.Translator.PeekTail()
	if !ok {
		if owedThrough(cfg.Log, lastLT(cfg.Log)) > 0 {
			return nil, loseRow(cfg, 0)
		}
		return nil, nil
	}
	return func(yield func(json.RawMessage, uint64) bool) {
		next, after, done := uint64(1), uint64(0), false
		arialog.Scan(cfg.Translator, 0, 0, func(e arialog.Entry[[]json.RawMessage]) bool {
			if e.LT != next {
				return false
			}
			for _, raw := range e.Payload {
				if len(raw) > 0 && !yield(raw, e.FigaroLT) {
					done = true
					return false
				}
			}
			next, after = next+1, e.FigaroLT
			done = after >= tail.FigaroLT
			return !done
		})
		if !done {
			_ = loseRow(cfg, after)
		}
	}, nil
}

func loseRow(cfg CatchUpConfig, after uint64) error {
	lost := &RowsLostError{Provider: cfg.Provider, Channel: cfg.channel(), FigaroLT: after}
	if a := attemptOf(cfg.Context); a != nil {
		a.lost(lost)
	} else {
		slog.Error("a translation row is gone and nobody asks again", "provider", cfg.Provider, "after_figaro_lt", after)
	}
	return lost
}

func owedThrough(log arialog.Log[message.Message], figaroLT uint64) int {
	entries, total := arialog.TailAfter(log, figaroLT)
	return total - len(entries) - genesisBelow(log, figaroLT)
}

func lastLT(log arialog.Log[message.Message]) uint64 {
	tail, _ := log.PeekTail()
	return tail.LT
}

func (cfg CatchUpConfig) channel() string {
	if cfg.Channel == "" {
		return cfg.Provider
	}
	return cfg.Channel
}
