package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/internal/provider"
)

const (
	thinkingAdaptive = "adaptive"
	thinkingBudgeted = "enabled"
	thinkingAsBefore = "a budget, and no unsigned thinking back"
)

type thinkingShapeRefused struct {
	err    error
	status int
	model  string
	takes  string
}

func (e *thinkingShapeRefused) Error() string { return e.err.Error() }

func (e *thinkingShapeRefused) Unwrap() error { return e.err }

func thinkingShapeRefusal(req nativeRequest, status int, body []byte, err error) error {
	if !provider.RefusesTheRequest(status) || req.Thinking == nil {
		return err
	}
	said := strings.ToLower(string(body))
	namesAdaptive := strings.Contains(said, thinkingAdaptive)
	switch req.Thinking.Type {
	case thinkingBudgeted:
		if namesAdaptive || strings.Contains(said, "thinking.type.enabled") {
			return &thinkingShapeRefused{err: err, status: status, model: req.Model, takes: thinkingAdaptive}
		}
	case thinkingAdaptive:
		if namesAdaptive {
			return &thinkingShapeRefused{err: err, status: status, model: req.Model, takes: thinkingBudgeted}
		}
	}
	return err
}

var causesOfTheirOwn = []string{
	"context_length_exceeded", "request_too_large",
	"model_not_found", "model_not_supported", "not_found_error",
	"authentication_error", "invalid_api_key", "permission_error", "access_denied",
	"billing_error", "insufficient_quota", "quota_exceeded",
	"rate_limit_error", "rate_limit_exceeded", "overloaded_error",
	"content_filter", "content_policy_violation",
}

var fieldsSentBefore = []string{"model", "max_tokens", "system", "tools", "stream"}

func namesAnotherCause(body []byte, err error) bool {
	var image *provider.ImageRefused
	var thinking *provider.ThinkingRefused
	if errors.As(err, &image) || errors.As(err, &thinking) {
		return true
	}
	var parsed struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	said := parsed.Error
	if slices.Contains(causesOfTheirOwn, said.Type) || slices.Contains(causesOfTheirOwn, said.Code) {
		return true
	}
	about := strings.ToLower(said.Param + " " + said.Message)
	for _, ours := range []string{"thinking", "signature", "output_config", "effort"} {
		if strings.Contains(about, ours) {
			return false
		}
	}
	if said.Param != "" {
		return true
	}
	place, _, placed := strings.Cut(said.Message, ":")
	field, _, _ := strings.Cut(place, ".")
	return placed && slices.Contains(fieldsSentBefore, field)
}

func asksSomethingNew(req nativeRequest, rows provider.RowSeq) bool {
	if provider.MayBeClaude(req.Model) {
		return false
	}
	if req.Thinking != nil && req.Thinking.Type == thinkingAdaptive {
		return true
	}
	for row := range rows {
		if carriesUnsignedThinking(row) {
			return true
		}
	}
	return false
}

func (a *Anthropic) shapeRefusal(req nativeRequest, rows provider.RowSeq, status int, body []byte, err error) error {
	if !provider.RefusesTheRequest(status) {
		return err
	}
	named := thinkingShapeRefusal(req, status, body, err)
	if _, ok := named.(*thinkingShapeRefused); ok {
		return named
	}
	if a.thinkingShape(req.Model) == thinkingAsBefore {
		return &thinkingShapeRefused{err: err, status: status, model: req.Model}
	}
	if namesAnotherCause(body, err) || !asksSomethingNew(req, rows) {
		return err
	}
	return &thinkingShapeRefused{err: err, status: status, model: req.Model, takes: thinkingAsBefore}
}

func (a *Anthropic) thinkingShape(model string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if shape := a.learnedShapes[model]; shape != "" {
		return shape
	}
	if provider.WantsThinkingBudget(model) {
		return thinkingBudgeted
	}
	return thinkingAdaptive
}

func (a *Anthropic) learnThinkingShape(model, shape string) (former string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.learnedShapes == nil {
		a.learnedShapes = map[string]string{}
	}
	former = a.learnedShapes[model]
	a.learnedShapes[model] = shape
	return former
}

func (a *Anthropic) sendInTheShapeTheModelTakes(ctx context.Context, send func() error) error {
	var first error
	var model, former, asked string
	for {
		err := send()
		var refused *thinkingShapeRefused
		if !errors.As(err, &refused) {
			if err != nil && asked == thinkingAsBefore {
				a.learnThinkingShape(model, former)
			}
			return err
		}
		unnamed := refused.takes == thinkingAsBefore
		if first != nil && !unnamed {
			a.learnThinkingShape(model, former)
			return first
		}
		if refused.takes == "" || ctx.Err() != nil || unnamed && provider.SingleAttempt(ctx) {
			return err
		}
		before := a.learnThinkingShape(refused.model, refused.takes)
		if provider.SingleAttempt(ctx) {
			return err
		}
		if first == nil {
			first, model, former = err, refused.model, before
		}
		asked = refused.takes
		why := "it names the thinking"
		if unnamed {
			why = "it names no cause"
		}
		slog.InfoContext(ctx, "the model refused the thinking request; resending once in another shape",
			"model", refused.model, "status", refused.status, "why", why, "shape", refused.takes)
	}
}
