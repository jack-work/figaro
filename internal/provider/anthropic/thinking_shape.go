package anthropic

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jack-work/figaro/internal/provider"
)

const (
	thinkingAdaptive = "adaptive"
	thinkingBudgeted = "enabled"
)

type thinkingShapeRefused struct {
	err   error
	model string
	takes string
}

func (e *thinkingShapeRefused) Error() string { return e.err.Error() }

func (e *thinkingShapeRefused) Unwrap() error { return e.err }

func thinkingShapeRefusal(req nativeRequest, status int, body []byte, err error) error {
	if status != http.StatusBadRequest || req.Thinking == nil {
		return err
	}
	said := strings.ToLower(string(body))
	namesAdaptive := strings.Contains(said, thinkingAdaptive)
	switch req.Thinking.Type {
	case thinkingBudgeted:
		if namesAdaptive || strings.Contains(said, "thinking.type.enabled") {
			return &thinkingShapeRefused{err: err, model: req.Model, takes: thinkingAdaptive}
		}
	case thinkingAdaptive:
		if namesAdaptive {
			return &thinkingShapeRefused{err: err, model: req.Model, takes: thinkingBudgeted}
		}
	}
	return err
}

func (a *Anthropic) thinkingShape(model string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if shape, learned := a.learnedShapes[model]; learned {
		return shape
	}
	if provider.WantsThinkingBudget(model) {
		return thinkingBudgeted
	}
	return thinkingAdaptive
}

func (a *Anthropic) learnThinkingShape(model, shape string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.learnedShapes == nil {
		a.learnedShapes = map[string]string{}
	}
	a.learnedShapes[model] = shape
}

func (a *Anthropic) forgetThinkingShape(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.learnedShapes, model)
}

func (a *Anthropic) sendInTheShapeTheModelTakes(ctx context.Context, send func() error) error {
	err := send()
	var refused *thinkingShapeRefused
	if !errors.As(err, &refused) || ctx.Err() != nil {
		return err
	}
	a.learnThinkingShape(refused.model, refused.takes)
	if provider.SingleAttempt(ctx) {
		return err
	}
	slog.InfoContext(ctx, "the model refused the shape of the thinking request; resending once in the other",
		"model", refused.model, "takes", refused.takes, "err", err)
	again := send()
	var both *thinkingShapeRefused
	if errors.As(again, &both) {
		a.forgetThinkingShape(refused.model)
		return err
	}
	return again
}
