package responses

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/provider"
)

type reasoningAsk string

const (
	askSummary   reasoningAsk = "reasoning.summary"
	askEncrypted reasoningAsk = "include"
	askEarlier   reasoningAsk = "earlier reasoning"
)

type modelAsk struct {
	model string
	ask   reasoningAsk
}

func refusedAsk(param, message string) reasoningAsk {
	switch {
	case param == string(askSummary) || strings.Contains(message, string(askSummary)):
		return askSummary
	case param == string(askEncrypted) || strings.Contains(message, "Encrypted content is not supported"):
		return askEncrypted
	}
	return ""
}

func (e *responseAPIError) namesNoCause() bool {
	switch e.code {
	case "invalid_request_error", "invalid_request", "invalid_value", "unsupported_parameter", "upstream_request_rejected":
		if e.status != 0 && !provider.RefusesTheRequest(e.status) {
			return false
		}
	case "provider_error":
		if !provider.RefusesTheRequest(e.status) {
			return false
		}
	default:
		return false
	}
	return e.param == "" || e.param == "reasoning" || strings.HasPrefix(e.param, string(askSummary)) || strings.HasPrefix(e.param, string(askEncrypted))
}

func (o responseRequestOptions) asks(ask reasoningAsk) bool {
	if ask == askSummary {
		return o.reasoning != nil && o.reasoning.Summary != ""
	}
	return ask == askEncrypted && len(o.include) > 0
}

func withoutEarlierReasoning(input []json.RawMessage) ([]json.RawMessage, bool) {
	var kept []json.RawMessage
	carried := false
	for _, raw := range input {
		var item map[string]json.RawMessage
		if json.Unmarshal(raw, &item) != nil {
			kept = append(kept, raw)
			continue
		}
		if string(item["type"]) == `"reasoning"` {
			carried = true
			continue
		}
		if _, named := item["id"]; named {
			delete(item, "id")
			if unnamed, err := json.Marshal(item); err == nil {
				raw = unnamed
			}
		}
		kept = append(kept, raw)
	}
	return kept, carried
}

func (o responseRequestOptions) without(ask reasoningAsk) responseRequestOptions {
	switch ask {
	case askEarlier:
		o.leaveOutEarlier = true
		return o
	case askEncrypted:
		o.include = nil
		return o
	}
	if o.reasoning != nil {
		kept := *o.reasoning
		kept.Summary = ""
		o.reasoning = &kept
		if kept == (responseReasoning{}) {
			o.reasoning = nil
		}
	}
	return o
}

func (p *Provider) refuses(model string, ask reasoningAsk) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusedAsks[modelAsk{model, ask}]
}

func (p *Provider) rememberRefusal(model string, asks ...reasoningAsk) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ask := range asks {
		p.refusedAsks[modelAsk{model, ask}] = true
	}
}

func (p *Provider) omits(ask reasoningAsk) bool {
	field, _, _ := strings.Cut(string(ask), ".")
	return slices.Contains(p.omitFields, field)
}

func summarySetByHand(snap form.Snapshot) bool {
	set, _, _ := responseOptionalString(snap, "system.reasoning_summary")
	return set != "" && set != "none"
}

func (p *Provider) sendAsking(ctx context.Context, token string, in provider.SendInput, bus provider.Bus, options responseRequestOptions) error {
	model, _, _ := p.settings()
	pinned := provider.SingleAttempt(ctx)
	for _, ask := range []reasoningAsk{askSummary, askEncrypted} {
		if pinned && (ask == askEncrypted || !summarySetByHand(in.Snapshot)) || p.neverReasons(model) || p.omits(ask) || p.refuses(model, ask) {
			options = options.without(ask)
		}
	}
	if p.refuses(model, askEarlier) {
		options = options.without(askEarlier)
	}
	for {
		err := p.sendWithToken(ctx, token, in, bus, options)
		var rejected *responseAPIError
		if !errors.As(err, &rejected) || !rejected.retryable {
			return err
		}
		if !options.asks(rejected.refused) {
			return p.sendPlain(ctx, token, in, bus, options, rejected, err)
		}
		p.rememberRefusal(model, rejected.refused)
		if provider.SingleAttempt(ctx) {
			return err
		}
		slog.InfoContext(ctx, "provider refused what was asked about reasoning; resending without it",
			"provider", p.name, "model", model, "refused", rejected.refused)
		options = options.without(rejected.refused)
	}
}

func (p *Provider) sendPlain(ctx context.Context, token string, in provider.SendInput, bus provider.Bus, options responseRequestOptions, rejected *responseAPIError, first error) error {
	if !rejected.namesNoCause() || provider.SingleAttempt(ctx) {
		return first
	}
	var asked []reasoningAsk
	for _, ask := range []reasoningAsk{askSummary, askEncrypted} {
		if options.asks(ask) {
			asked = append(asked, ask)
		}
	}
	if !options.leaveOutEarlier {
		input, err := p.inputFor(ctx, in)
		if err != nil {
			return first
		}
		if _, carried := withoutEarlierReasoning(input); carried {
			asked = append(asked, askEarlier)
		}
	}
	if len(asked) == 0 {
		return first
	}
	for _, ask := range asked {
		options = options.without(ask)
	}
	model, _, _ := p.settings()
	slog.InfoContext(ctx, "provider refused the request and named no cause; resending without what was asked about reasoning",
		"provider", p.name, "model", model)
	err := p.sendWithToken(ctx, token, in, bus, options)
	var again *responseAPIError
	if errors.As(err, &again) && (provider.RefusesTheRequest(again.status) || again.retryable && again.namesNoCause()) {
		return first
	}
	if err == nil {
		if len(asked) > 1 {
			asked = slices.DeleteFunc(asked, func(ask reasoningAsk) bool { return ask == askEarlier })
		}
		p.rememberRefusal(model, asked...)
	}
	return err
}
