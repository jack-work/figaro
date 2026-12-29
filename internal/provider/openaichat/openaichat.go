package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"text/template"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/catalogmaps"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/upstream"
	"github.com/jack-work/figaro/internal/wirelog"
)

type Provider struct {
	auth       auth.TokenResolver
	mu         sync.Mutex
	Model      string
	MaxTokens  int
	HTTPClient *http.Client

	Route provider.Route

	CacheOpen      func(aria string) (arialog.Log[[]json.RawMessage], error)
	CacheNamespace string
	cache          arialog.Log[[]json.RawMessage]

	markMode provider.MarkMode
	habits   map[string]reasoningHabit

	Templates *template.Template

	Catalog *catalog.Reader
}

func New(knobs provider.Knobs, resolver auth.TokenResolver, route provider.Route,
	cacheOpen func(aria string) (arialog.Log[[]json.RawMessage], error)) (*Provider, error) {
	if resolver == nil {
		return nil, fmt.Errorf("openaichat: nil token resolver")
	}
	if route.BaseURL == "" {
		return nil, fmt.Errorf("openaichat: route has no base URL")
	}
	return &Provider{
		auth:           resolver,
		Model:          knobs.Model,
		MaxTokens:      knobs.MaxTokens,
		HTTPClient:     &http.Client{Transport: &wirelog.Transport{Inner: upstream.Shared()}},
		Route:          route,
		CacheOpen:      cacheOpen,
		CacheNamespace: route.Name,
		markMode:       provider.MarkAuto,
	}, nil
}

func (p *Provider) Name() string { return p.Route.Name }

func (p *Provider) Fingerprint() string {
	p.mu.Lock()
	mode := p.markMode
	p.mu.Unlock()
	shape := "strings"
	if p.Route.MarkPlan(mode).Blocks {
		shape = "blocks"
	}
	return "openai-chat/" + p.Route.Name + "/" + shape + "/v6"
}

func (p *Provider) SetModel(model string) {
	p.mu.Lock()
	p.Model = model
	p.mu.Unlock()
}

func (p *Provider) resolveModel(snap form.Snapshot) string {
	if v := snap.Lookup("system.model"); v != nil {
		return p.Route.QualifyModel(*v)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Route.QualifyModel(p.Model)
}

func (p *Provider) SetMarkMode(mode provider.MarkMode) {
	p.mu.Lock()
	p.markMode = mode
	p.mu.Unlock()
}

func (p *Provider) plan() provider.MarkPlan {
	p.mu.Lock()
	mode := p.markMode
	p.mu.Unlock()
	return p.Route.MarkPlan(mode)
}

func (p *Provider) Models(ctx context.Context) ([]provider.ModelInfo, error) {
	resp, err := auth.SendRenewing(p.credential(), func(token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", p.Route.ModelsURL(), nil)
		if err != nil {
			return nil, err
		}
		p.authorize(req, token)
		return p.HTTPClient.Do(req)
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("%s models API %d: %s", p.Route.Name, resp.StatusCode, body)
	}
	reader := p.Catalog
	if reader == nil {
		if reader, err = catalog.New(catalogmaps.Builtin("generic"), nil); err != nil {
			return nil, err
		}
	}
	listed, _, err := reader.Page(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s models: %w", p.Route.Name, err)
	}
	out := make([]provider.ModelInfo, 0, len(listed))
	for _, m := range listed {
		out = append(out, provider.ModelInfo{ID: m.ID, Provider: p.Route.Name, Entry: m.Entry})
	}
	return out, nil
}

func (p *Provider) credential() auth.TokenResolver {
	if p.Route.AuthOptional {
		return auth.Optional(p.auth)
	}
	return p.auth
}

func (p *Provider) authorize(req *http.Request, token string) {
	for k, v := range p.Route.Headers {
		req.Header.Set(k, v)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func (p *Provider) Send(ctx context.Context, in provider.SendInput, bus provider.Bus) error {
	return provider.SendWhole(ctx, in.AriaID, in.RowsMemory, bus, func(ctx context.Context, bus provider.Bus) error {
		return p.send(ctx, in, bus)
	})
}

func (p *Provider) send(ctx context.Context, in provider.SendInput, bus provider.Bus) (err error) {
	ctx = wirelog.WithAria(ctx, in.AriaID)
	if dir := in.Snapshot.Lookup("system.environment.figaro_wire_dir"); dir != nil && *dir != "" {
		ctx = wirelog.WithLogging(ctx, in.AriaID, *dir)
	}
	p.SetMarkMode(provider.ResolveMarkMode(in.Snapshot))

	cache, err := p.cacheFor(in.AriaID)
	if err != nil {
		return err
	}
	src, err := p.catchUp(ctx, in.FigLog, cache, in.Form, in.Studies)
	if err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("empty context")
	}

	req, err := p.assemble(src, in.Snapshot, in.Tools, in.MaxTokens, in.AriaID)
	if err != nil {
		return err
	}
	blocks := p.plan().Blocks
	habit := p.reasoningHabitOf(req.Model)
	req = habit.shape(req, blocks)
	body, err := p.requestBody(ctx, req, in)
	if err != nil {
		return err
	}

	ctx, settle := provider.WatchFirstByte(ctx, provider.FirstByteTimeout(in.Snapshot))
	defer func() { err = provider.NameStreamCut(settle(err), p.Route.Name) }()
	resp, err := p.post(ctx, req, body)
	if err != nil {
		return err
	}
	defer func() { resp.Body.Close() }()
	var unnamed error
	for resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if unnamed != nil && provider.RefusesTheRequest(resp.StatusCode) {
			return unnamed
		}
		refusal := provider.RejectedStatus(resp.StatusCode, fmt.Errorf("%s: HTTP %d: %s", p.Route.Name, resp.StatusCode, errBody))
		healed, why := habit.afterRefusal(req, resp.StatusCode, errBody)
		if why == "" {
			refusal = imagesRefusalOf(resp.StatusCode, errBody, refusal)
			if provider.SingleAttempt(ctx) || !mayBeOverReasoning(req, resp.StatusCode, errBody) {
				return refusal
			}
			unnamed, healed = refusal, reasoningHabit{history: historyNeverSent}
			why = "the refusal names no cause: asking once with no effort and no earlier reasoning"
		}
		p.logHeal(req.Model, resp.StatusCode, why)
		if provider.SingleAttempt(ctx) {
			p.rememberHabit(req.Model, healed)
			return refusal
		}
		habit, req = healed, healed.shape(req, blocks)
		if body, err = p.requestBody(ctx, req, in); err != nil {
			return err
		}
		again, err := p.post(ctx, req, body)
		if err != nil {
			return err
		}
		resp = again
	}

	out, err := drainSSE(ctx, resp.Body, bus)
	var inside *errorInStream
	if errors.As(err, &inside) {
		return err
	}
	p.rememberHabit(req.Model, habit)
	if err != nil {
		partial := out.toIRMessage()
		if !errors.Is(err, context.Canceled) || len(partial.Content) == 0 {
			return err
		}
		partial.StopReason = message.StopAborted
		partial.Timestamp = time.Now().UnixMilli()
		if perr := p.handOver(partial, out, bus); perr != nil {
			return perr
		}
		return err
	}
	if out.Usage == nil {
		slog.Warn("no usage block in response; token accounting for this turn is unavailable",
			"route", p.Route.Name, "model", req.Model,
			"hint", "gateway must send stream_options.include_usage")
	}
	msg := out.toIRMessage()
	if len(msg.Content) == 0 && msg.StopReason != message.StopLength {
		return provider.CheckCompletion(p.Route.Name, msg, out.StopReason)
	}
	msg.Timestamp = time.Now().UnixMilli()

	return p.handOver(msg, out, bus)
}

func (p *Provider) requestBody(ctx context.Context, req chatRequest, in provider.SendInput) (*provider.RequestBody, error) {
	fitted, err := provider.ShapeRequest(p.Route.Name, provider.SliceRows(req.Messages, nil), in, p.Route.MaxRequestBytes, provider.ChatImages, func(r provider.RowSeq) provider.BodyFunc {
		q := req
		q.Messages, _ = provider.CollectRows(r)
		return bodyFunc(q)
	})
	if err != nil {
		return nil, err
	}
	req.Messages, _ = provider.CollectRows(fitted)
	body, err := provider.NewRequestBody(bodyFunc(req), provider.StreamsRequestBody(in.Snapshot))
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	figOtel.Event(ctx, "provider.request_built", attribute.Int("bytes", body.Len()))
	return body, nil
}

func (p *Provider) post(ctx context.Context, req chatRequest, body *provider.RequestBody) (*http.Response, error) {
	resp, err := auth.SendRenewing(p.credential(), func(token string) (*http.Response, error) {
		httpReq, err := http.NewRequestWithContext(ctx, "POST", p.Route.MessagesURL(), nil)
		if err != nil {
			return nil, fmt.Errorf("create request: %w", err)
		}
		body.Attach(httpReq)
		httpReq.Header.Set("Content-Type", "application/json")
		if req.SessionID != "" {
			httpReq.Header.Set("x-session-id", req.SessionID)
		}
		p.authorize(httpReq, token)
		provider.StampCaller(ctx, httpReq.Header)
		return p.HTTPClient.Do(httpReq)
	})
	if err != nil {
		return nil, err
	}
	provider.RecordRou2Upstream(ctx, resp.Header)
	return resp, nil
}

func (p *Provider) handOver(msg message.Message, out assembled, bus provider.Bus) error {
	bus.PushMessageEnd(string(msg.StopReason))
	native, err := p.assistantCache(msg, out)
	if err != nil {
		return fmt.Errorf("%s cache assistant: %w", p.Route.Name, err)
	}
	bus.PushFigaro(msg, native)
	return nil
}

func (p *Provider) assemble(src provider.RowSeq, snapshot form.Snapshot,
	tools []provider.Tool, maxTokens int, ariaID string) (chatRequest, error) {
	if maxTokens == 0 {
		maxTokens = p.MaxTokens
	}
	plan := p.plan()

	req := chatRequest{
		Model:         p.resolveModel(snapshot),
		Stream:        true,
		StreamOptions: &streamOptions{IncludeUsage: true},
		MaxTokens:     maxTokens,
		Tools:         projectTools(tools),

		ReasoningEffort: effortOf(snapshot),
	}
	if sys, err := systemMessage(snapshot, plan.Blocks); err != nil {
		return chatRequest{}, err
	} else if sys != nil {
		raw, merr := json.Marshal(*sys)
		if merr != nil {
			return chatRequest{}, fmt.Errorf("marshal system message: %w", merr)
		}
		req.Messages = append(req.Messages, raw)
	}
	for row := range src {
		req.Messages = append(req.Messages, row)
	}

	if p.Route.Caps.SessionKey {
		key := provider.SessionKey(ariaID)
		req.SessionID = key
		req.PromptCacheKey = key
	}
	markRequest(&req, provider.ResolveCachePolicy(snapshot), plan, p.Route.Caps)
	if n := countCacheMarkers(req); n > provider.MaxCacheBreakpoints {
		return chatRequest{}, fmt.Errorf("%s: %d cache markers exceeds the API cap of %d",
			p.Route.Name, n, provider.MaxCacheBreakpoints)
	}
	return req, nil
}

func (p *Provider) encode(msg message.Message, prevSnapshot form.Snapshot) ([]json.RawMessage, error) {
	reminders := p.renderPatches(msg.Patches, prevSnapshot)
	reminders = append(reminders, provider.StudyReminderTexts(msg, prevSnapshot)...)
	reminders = append(reminders, provider.ForkReminderTexts(msg, prevSnapshot)...)
	msgs, err := encodeMessage(msg, p.plan().Blocks, reminders)
	if err != nil {
		return nil, err
	}
	return marshalRows(msgs)
}

func marshalRows(msgs []chatMessage) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(msgs))
	for _, m := range msgs {
		raw, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("marshal chat message: %w", err)
		}
		out = append(out, raw)
	}
	return out, nil
}

func (p *Provider) renderPatches(patches []message.Patch, snap form.Snapshot) []string {
	var out []string
	form.FoldRender(snap, patches, p.Templates,
		func(r form.RenderedEntry) {
			out = append(out, provider.Reminder(r.Key, r.Body))
		},
		func(err error) { slog.Warn("openaichat: render patch", "err", err) })
	return out
}

func (p *Provider) assistantCache(msg message.Message, out assembled) (provider.AssistantCache, error) {
	msgs, err := encodeMessage(msg, p.plan().Blocks, nil)
	if err != nil {
		return provider.AssistantCache{}, err
	}
	for i := range msgs {
		if err := out.returnReasoningWith(&msgs[i]); err != nil {
			return provider.AssistantCache{}, err
		}
	}
	encoded, err := marshalRows(msgs)
	if err != nil {
		return provider.AssistantCache{}, err
	}
	return provider.AssistantCache{
		Namespace:   p.CacheNamespace,
		Payload:     encoded,
		Fingerprint: p.Fingerprint(),
	}, nil
}

func (p *Provider) cacheFor(aria string) (arialog.Log[[]json.RawMessage], error) {
	if aria == "" || p.CacheOpen == nil {
		return nil, nil
	}
	p.mu.Lock()
	cached := p.cache
	p.mu.Unlock()
	if cached != nil {
		if !p.invalidateIfStale(cached) {
			return nil, nil
		}
		return cached, nil
	}
	s, err := p.CacheOpen(aria)
	if err != nil {
		return nil, fmt.Errorf("openaichat open translator log: %w", err)
	}
	if !p.invalidateIfStale(s) {
		return nil, fmt.Errorf("openaichat: %w", provider.ErrRowsUnchecked)
	}
	p.mu.Lock()
	p.cache = s
	p.mu.Unlock()
	return s, nil
}

func (p *Provider) invalidateIfStale(s arialog.Log[[]json.RawMessage]) bool {
	want := p.Fingerprint()
	stored, cleared, err := provider.ClearStaleTranslationCache(s, want)
	if err != nil {
		slog.Warn("openaichat clear stale cache", "stored", stored, "current", want, "err", err)
		return false
	}
	if cleared {
		slog.Info("openaichat cleared stale cache", "stored", stored, "current", want)
	}
	return true
}

//nolint:lll // signature mirrors the other providers
func (p *Provider) catchUp(ctx context.Context, figLog arialog.Log[message.Message], rows arialog.Log[[]json.RawMessage],
	form provider.Form, studies map[string]provider.Form) (provider.RowSeq, error) {
	seq, err := provider.RequestRows(provider.CatchUpConfig{
		Context:     ctx,
		Log:         figLog,
		Translator:  rows,
		Form:        form,
		Studies:     studies,
		Phase:       provider.TracePhases(ctx),
		Fingerprint: p.Fingerprint(),
		Provider:    p.Name(),
		Channel:     p.CacheNamespace,
		Encode:      p.encode,
		ReportEncodeError: func(lt uint64, err error) {
			slog.Warn("openaichat encode failed", "lt", lt, "err", err)
		},
		ReportWriteError: func(lt uint64, err error) {
			slog.Warn("openaichat write row failed", "lt", lt, "err", err)
		},
		ReportStopped: provider.LogCatchUpStopped(p.Name()),
	})
	if err != nil {
		return nil, fmt.Errorf("openaichat catch up: %w", err)
	}
	return seq, nil
}

func (p *Provider) EncodeMessage(msg message.Message, prev form.Snapshot) ([]json.RawMessage, error) {
	return p.encode(msg, prev)
}

func (p *Provider) TranslatorChannel() string { return p.CacheNamespace }

func imagesRefusalOf(status int, body []byte, err error) error {
	if status != http.StatusBadRequest {
		return err
	}
	var parsed struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Error.Code != "unsupported_capability" ||
		!strings.Contains(parsed.Error.Message, "carries an image") {
		return err
	}
	return &provider.ImagesRefused{Err: err}
}
