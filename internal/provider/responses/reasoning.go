package responses

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jack-work/figaro/internal/provider"
)

type reasoningAsk string

const (
	askSummary   reasoningAsk = "reasoning.summary"
	askEncrypted reasoningAsk = "include"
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

func (o responseRequestOptions) asks(ask reasoningAsk) bool {
	if ask == askSummary {
		return o.reasoning != nil && o.reasoning.Summary != ""
	}
	return ask == askEncrypted && len(o.include) > 0
}

func (o responseRequestOptions) without(ask reasoningAsk) responseRequestOptions {
	if ask == askEncrypted {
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

func (p *Provider) rememberRefusal(model string, ask reasoningAsk) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refusedAsks[modelAsk{model, ask}] = true
}

func (p *Provider) sendAsking(ctx context.Context, token string, in provider.SendInput, bus provider.Bus, options responseRequestOptions) error {
	model, _, _ := p.settings()
	for _, ask := range []reasoningAsk{askSummary, askEncrypted} {
		if p.neverReasons(model) || p.refuses(model, ask) {
			options = options.without(ask)
		}
	}
	for {
		err := p.sendWithToken(ctx, token, in, bus, options)
		var rejected *responseAPIError
		if !errors.As(err, &rejected) || !rejected.retryable || !options.asks(rejected.refused) {
			return err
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
