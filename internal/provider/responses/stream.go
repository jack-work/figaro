package responses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/provider"
)

type responseObject struct {
	ID                string            `json:"id"`
	Output            []json.RawMessage `json:"output"`
	Status            string            `json:"status"`
	Usage             responseUsage     `json:"usage"`
	Error             json.RawMessage   `json:"error"`
	IncompleteDetails struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type responseUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type responseStreamEvent struct {
	Type         string             `json:"type"`
	Delta        string             `json:"delta"`
	Item         responseOutputItem `json:"item"`
	ItemID       string             `json:"item_id"`
	CallID       string             `json:"call_id"`
	Name         string             `json:"name"`
	Arguments    json.RawMessage    `json:"arguments"`
	Response     responseObject     `json:"response"`
	Error        json.RawMessage    `json:"error"`
	OutputIndex  *int               `json:"output_index"`
	ContentIndex int                `json:"content_index"`
	SummaryIndex int                `json:"summary_index"`
}

type responseOutputItem struct {
	Type      string            `json:"type"`
	ID        string            `json:"id"`
	Role      string            `json:"role"`
	Status    string            `json:"status"`
	Content   []responseContent `json:"content"`
	Summary   []responseContent `json:"summary"`
	CallID    string            `json:"call_id"`
	Name      string            `json:"name"`
	Arguments json.RawMessage   `json:"arguments"`
}

type responsePartial struct {
	parts   []*responsePart
	indexed map[int]*responsePart
}

type responsePart struct {
	index *int
	kind  string
	raw   json.RawMessage
	call  *responseCall
	text  map[int]*strings.Builder
}

func (p *responsePartial) part(event responseStreamEvent, kind string, call *responseCall) *responsePart {
	if call != nil && call.part != nil {
		return call.part
	}
	if event.OutputIndex != nil && p.indexed != nil {
		if part := p.indexed[*event.OutputIndex]; part != nil {
			return part
		}
	}
	if event.OutputIndex != nil && event.Type == "response.output_item.done" && call == nil && len(p.parts) > 0 {
		last := p.parts[len(p.parts)-1]
		if last.index == nil && last.kind == kind && last.raw == nil {
			last.index = event.OutputIndex
			if p.indexed == nil {
				p.indexed = map[int]*responsePart{}
			}
			p.indexed[*event.OutputIndex] = last
			return last
		}
	}
	if event.OutputIndex == nil && call == nil && len(p.parts) > 0 {
		last := p.parts[len(p.parts)-1]
		if last.kind == kind && last.raw == nil {
			return last
		}
	}
	part := &responsePart{index: event.OutputIndex, kind: kind, call: call, text: map[int]*strings.Builder{}}
	p.parts = append(p.parts, part)
	if event.OutputIndex != nil {
		if p.indexed == nil {
			p.indexed = map[int]*responsePart{}
		}
		p.indexed[*event.OutputIndex] = part
	}
	if call != nil {
		call.part = part
	}
	return part
}

func (p *responsePart) appendText(index int, text string) {
	b := p.text[index]
	if b == nil {
		b = &strings.Builder{}
		p.text[index] = b
	}
	b.WriteString(text)
}

func (p *responsePartial) outputItems() []json.RawMessage {
	parts := append([]*responsePart(nil), p.parts...)
	allIndexed := true
	for _, part := range parts {
		if part.index == nil {
			allIndexed = false
			break
		}
	}
	if allIndexed {
		sort.SliceStable(parts, func(i, j int) bool { return *parts[i].index < *parts[j].index })
	}
	var out []json.RawMessage
	for _, part := range parts {
		if part.call != nil && !part.call.ready {
			continue
		}
		if part.raw != nil {
			if vetted, ok := vetResponseMessageItem(part.raw); ok {
				out = append(out, vetted)
			}
			continue
		}
		var item any
		if call := part.call; call != nil {
			item = map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": call.arguments.String()}
		} else {
			idxs := make([]int, 0, len(part.text))
			for i := range part.text {
				idxs = append(idxs, i)
			}
			sort.Ints(idxs)
			var content []map[string]string
			kind := "output_text"
			if part.kind == "reasoning" {
				kind = "summary_text"
			}
			for _, i := range idxs {
				if text := part.text[i].String(); text != "" {
					content = append(content, map[string]string{"type": kind, "text": text})
				}
			}
			if len(content) == 0 {
				continue
			}
			if part.kind == "reasoning" {
				item = map[string]any{"type": "reasoning", "summary": content}
			} else {
				item = map[string]any{"type": "message", "role": "assistant", "content": content}
			}
		}
		if b, err := json.Marshal(item); err == nil {
			out = append(out, quarantineResponseItem(b))
		}
	}
	return out
}

type responseCall struct {
	ID        string
	Name      string
	arguments strings.Builder
	ready     bool
	decoded   map[string]interface{}
	part      *responsePart
}

type responseStreamObserver interface {
	Event(string, int)
	ArgumentDelta(int, bool)
	UnknownEvent()
	ToolStart()
}

type responseStreamState struct {
	calls   map[string]*responseCall
	items   map[string]*responseCall
	byIndex map[int]*responseCall
	partial responsePartial
	started bool
	events  int
}

func (s *responseStreamState) anyCallReady() bool {
	for _, call := range s.calls {
		if call.ready {
			return true
		}
	}
	return false
}

func newResponseStreamState() *responseStreamState {
	return &responseStreamState{calls: map[string]*responseCall{}, items: map[string]*responseCall{}, byIndex: map[int]*responseCall{}}
}

func readResponseStream(ctx context.Context, next responseFrames, bus provider.Bus, observers ...responseStreamObserver) (responseObject, error) {
	state := newResponseStreamState()
	for {
		raw, err := next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return responseObject{Output: state.partial.outputItems()}, ctx.Err()
			}
			cut := &provider.StreamCut{Awaited: "response.completed", Events: state.events}
			if !errors.Is(err, io.EOF) {
				cut.Err = err
			}
			if !state.anyCallReady() {
				return responseObject{}, cut
			}
			return responseObject{Output: state.partial.outputItems()}, cut
		}
		state.events++
		provider.SawByte(ctx)
		var event responseStreamEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return responseObject{Output: state.partial.outputItems()}, fmt.Errorf("responses: decode event: %w", err)
		}
		for _, o := range observers {
			o.Event(event.Type, len(raw))
		}
		response, terminal, err := state.consume(event, raw, bus, observers)
		if terminal || err != nil {
			if err != nil {
				var rejected *responseAPIError
				if errors.As(err, &rejected) {
					rejected.retryable = !state.started && len(response.Output) == 0
				}
				if response.Output == nil {
					response.Output = state.partial.outputItems()
				}
			}
			return response, err
		}
	}
}

func (s *responseStreamState) consume(event responseStreamEvent, raw json.RawMessage, bus provider.Bus, observers []responseStreamObserver) (responseObject, bool, error) {
	fail := func(err error) (responseObject, bool, error) { return responseObject{}, false, err }
	switch event.Type {
	case "response.output_text.delta":
		if event.Delta != "" {
			s.started = true
			s.partial.part(event, "message", nil).appendText(event.ContentIndex, event.Delta)
			bus.PushDelta(message.Content{Type: message.ContentProse, Text: event.Delta})
		}
	case "response.reasoning.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if event.Delta != "" {
			s.started = true
			index := event.ContentIndex
			if event.Type == "response.reasoning_summary_text.delta" {
				index = event.SummaryIndex
			}
			s.partial.part(event, "reasoning", nil).appendText(index, event.Delta)
			bus.PushDelta(message.Content{Type: message.ContentThinking, Text: event.Delta})
		}
	case "response.output_item.added", "response.output_item.done":
		s.started = true
		var call *responseCall
		if event.Item.Type == "function_call" {
			if event.Item.CallID == "" || event.Item.Name == "" {
				return fail(fmt.Errorf("responses: function call missing call_id or name"))
			}
			call = s.calls[event.Item.CallID]
			newCall := call == nil
			if newCall {
				call = ensureResponseCall(s.calls, event.Item.CallID, event.Item.Name)
				for _, o := range observers {
					o.ToolStart()
				}
				bus.PushToolInvokeStart(call.ID, call.Name)
			} else if call.Name != event.Item.Name {
				return fail(fmt.Errorf("responses: function name changed during stream"))
			}
			if event.OutputIndex != nil {
				if old := s.byIndex[*event.OutputIndex]; old != nil && old != call {
					return fail(fmt.Errorf("responses: output index reused for another function"))
				}
				s.byIndex[*event.OutputIndex] = call
			}
			if event.Item.ID != "" && call.part == nil {
				s.items[event.Item.ID] = call
			}
			if event.Item.Arguments != nil {
				args := responseArgumentBytes(event.Item.Arguments)
				if err := call.setArguments(args); err != nil {
					return fail(err)
				}
				if newCall && event.Type == "response.output_item.added" && len(args) > 0 {
					bus.PushToolInvokeDelta(call.ID, string(args))
				}
			}
		}
		part := s.partial.part(event, event.Item.Type, call)
		if part.kind != event.Item.Type || part.call != call {
			return fail(fmt.Errorf("responses: output index changed item identity"))
		}
		if event.Type == "response.output_item.done" {
			if call != nil {
				if err := readyResponseCall(call, bus); err != nil {
					return fail(err)
				}
			}
			var envelope struct {
				Item json.RawMessage `json:"item"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				return fail(err)
			}
			part.raw = quarantineResponseItem(envelope.Item)
		}
	case "response.function_call_arguments.delta":
		call := responseCallFor(s.calls, s.items, s.byIndex, event)
		for _, o := range observers {
			o.ArgumentDelta(len(event.Delta), call != nil)
		}
		if call != nil && event.Delta != "" {
			if call.ready {
				return fail(fmt.Errorf("responses: argument delta after completed function call"))
			}
			call.arguments.WriteString(event.Delta)
			bus.PushToolInvokeDelta(call.ID, event.Delta)
		}
	case "response.function_call_arguments.done":
		call := responseCallFor(s.calls, s.items, s.byIndex, event)
		if call == nil {
			return fail(fmt.Errorf("responses: completed arguments have no announced function call"))
		}
		if event.Arguments != nil {
			if err := call.setArguments(responseArgumentBytes(event.Arguments)); err != nil {
				return fail(err)
			}
		}
		if err := readyResponseCall(call, bus); err != nil {
			return fail(err)
		}
	case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "response.canceled", "error":
		response := event.Response
		if response.Status == "" {
			response.Status = strings.TrimPrefix(event.Type, "response.")
		}
		if event.Type == "error" {
			response.Status = "failed"
		}
		var terminalErr error
		switch response.Status {
		case "completed":
		case "failed":
			terminalErr = responseFailure(event.Error, response.Error)
		case "cancelled", "canceled":
			terminalErr = fmt.Errorf("responses: response cancelled by provider")
		case "incomplete":
			if response.IncompleteDetails.Reason != "max_output_tokens" {
				terminalErr = &responseIncompleteError{reason: response.IncompleteDetails.Reason}
			}
		default:
			return fail(fmt.Errorf("responses: unexpected terminal response status"))
		}
		if err := s.reconcile(&response); err != nil {
			return fail(err)
		}
		return response, true, terminalErr
	case "response.created", "response.in_progress", "response.queued",
		"response.content_part.added", "response.content_part.done", "response.output_text.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.done", "response.reasoning_text.done", "response.reasoning.done":
	default:
		for _, o := range observers {
			o.UnknownEvent()
		}
	}
	return responseObject{}, false, nil
}

func (s *responseStreamState) reconcile(response *responseObject) error {
	if response.Output == nil || (response.Status != "completed" && len(response.Output) == 0) {
		response.Output = s.partial.outputItems()
	}
	out := make([]json.RawMessage, 0, len(response.Output))
	seen := map[string]bool{}
	for _, raw := range response.Output {
		var item responseOutputItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return fmt.Errorf("responses: decode terminal item: %w", err)
		}
		if item.Type != "function_call" {
			if vetted, ok := vetResponseMessageItem(raw); ok {
				out = append(out, vetted)
			}
			continue
		}
		if item.CallID == "" || item.Name == "" {
			return fmt.Errorf("responses: terminal function missing call_id or name")
		}
		if seen[item.CallID] {
			return fmt.Errorf("responses: duplicate terminal function call_id")
		}
		seen[item.CallID] = true
		call := s.calls[item.CallID]
		if item.Status == "in_progress" || item.Status == "incomplete" || (response.Status != "completed" && item.Status != "completed" && (call == nil || !call.ready)) {
			if call != nil && call.ready {
				return fmt.Errorf("responses: completed function became incomplete")
			}
			continue
		}
		if call == nil {
			call = ensureResponseCall(s.calls, item.CallID, item.Name)
		}
		if call.Name != item.Name {
			return fmt.Errorf("responses: terminal function name changed")
		}
		if err := call.setArguments(responseArgumentBytes(item.Arguments)); err != nil {
			return err
		}
		out = append(out, quarantineResponseItem(raw))
	}
	for id, call := range s.calls {
		if call.ready && !seen[id] {
			return fmt.Errorf("responses: terminal output omitted a completed function call")
		}
	}
	response.Output = out
	return nil
}

func ensureResponseCall(calls map[string]*responseCall, id, name string) *responseCall {
	if id == "" {
		return nil
	}
	if call := calls[id]; call != nil {
		return call
	}
	call := &responseCall{ID: id, Name: name}
	calls[id] = call
	return call
}

func responseCallFor(calls map[string]*responseCall, items map[string]*responseCall, byIndex map[int]*responseCall, event responseStreamEvent) *responseCall {
	var call *responseCall
	if event.CallID != "" {
		call = calls[event.CallID]
		if call == nil {
			return nil
		}
	}
	if item := items[event.ItemID]; item != nil {
		if call != nil && call != item {
			return nil
		}
		call = item
	}
	if event.OutputIndex != nil {
		if indexed := byIndex[*event.OutputIndex]; indexed != nil {
			if call != nil && call != indexed {
				return nil
			}
			call = indexed
		}
	}
	return call
}

func (call *responseCall) setArguments(raw []byte) error {
	if call.ready {
		args := responseArguments(string(raw))
		if !reflect.DeepEqual(args, call.decoded) {
			return fmt.Errorf("responses: completed function arguments changed")
		}
		return nil
	}
	call.arguments.Reset()
	call.arguments.Write(raw)
	return nil
}

func responseArguments(raw string) map[string]interface{} {
	arguments, err := decodeResponseArguments(raw)
	if err != nil {
		return message.MalformedArgs(raw)
	}
	return arguments
}

func readyResponseCall(call *responseCall, bus provider.Bus) error {
	if call.ready {
		return nil
	}
	if call.ID == "" || call.Name == "" {
		return fmt.Errorf("responses: function call missing call_id or name")
	}
	call.decoded = responseArguments(call.arguments.String())
	call.ready = true
	bus.PushToolReady(message.Content{Type: message.ContentToolInvoke, ToolCallID: call.ID, ToolName: call.Name, Arguments: call.decoded})
	return nil
}

func responseArgumentBytes(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var encoded string
		if json.Unmarshal(trimmed, &encoded) == nil {
			return []byte(encoded)
		}
	}
	return raw
}

type responseAPIError struct {
	code      string
	status    int
	retryable bool
	refused   reasoningAsk
	param     string
	said      string
}

func (e *responseAPIError) DiagnosticCode() string { return e.code }

func (e *responseAPIError) HTTPStatus() int { return e.status }

func (e *responseAPIError) Error() string {
	what, why := "provider rejected request", e.code
	if e.quotaSpent() {
		what = "the provider's quota is spent"
	}
	if e.status != 0 {
		why = fmt.Sprintf("%s, status %d", e.code, e.status)
	}
	text := fmt.Sprintf("responses: %s (%s)", what, why)
	if e.said != "" && (e.quotaSpent() || e.accessDenied()) {
		text += ": " + e.said
	}
	return text
}

func (e *responseAPIError) quotaSpent() bool {
	switch e.code {
	case "quota_exceeded", "insufficient_quota", "usage_limit_reached":
		return true
	}
	return e.status == http.StatusPaymentRequired
}

func (e *responseAPIError) accessDenied() bool {
	switch e.code {
	case "permission_denied", "permission_error", "client_attestation_denied":
		return true
	}
	return e.status == http.StatusForbidden
}

const longestSaid = 300

var credentialShaped = regexp.MustCompile(`(?i)bearer\s+\S+|[A-Za-z0-9_\-+=.~]{32,}`)

func safeToSay(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
	text = credentialShaped.ReplaceAllString(strings.Join(words, " "), "[...]")
	if runes := []rune(text); len(runes) > longestSaid {
		text = string(runes[:longestSaid]) + "..."
	}
	return text
}

func responseFailure(payloads ...json.RawMessage) error {
	for _, raw := range payloads {
		var e struct {
			Code    any    `json:"code"`
			Type    string `json:"type"`
			Status  int    `json:"status"`
			Param   string `json:"param"`
			Message string `json:"message"`
		}
		if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &e) != nil {
			continue
		}
		code, _ := e.Code.(string)
		if number, ok := e.Code.(float64); ok && e.Status == 0 {
			e.Status = int(number)
		}
		if code == "" {
			code = e.Type
		}
		switch code {
		case "unauthorized", "invalid_api_key", "authentication_error", "rate_limit_exceeded", "rate_limit_error", "invalid_request_error", "invalid_request", "invalid_value", "unsupported_parameter", "model_not_found", "permission_denied", "server_error", "internal_error", "overloaded_error", "context_length_exceeded",
			"quota_exceeded", "insufficient_quota", "usage_limit_reached", "permission_error", "client_attestation_denied",
			"upstream_request_rejected", "unsupported_api_for_model":
		default:
			code = "provider_error"
		}
		if e.Status < 400 || e.Status > 599 {
			e.Status = 0
		}
		return &responseAPIError{code: code, status: e.Status, refused: refusedAsk(e.Param, e.Message), param: e.Param, said: safeToSay(e.Message)}
	}
	return &responseAPIError{code: "provider_error"}
}

func safeResponseReason(reason string) string {
	switch reason {
	case "max_output_tokens", "content_filter", "steered":
		return reason
	default:
		return "unknown reason"
	}
}

func vetResponseMessageItem(raw json.RawMessage) (json.RawMessage, bool) {
	var item struct {
		Type    string            `json:"type"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &item) != nil || item.Type != "message" {
		return raw, true
	}
	kept := make([]json.RawMessage, 0, len(item.Content))
	for _, part := range item.Content {
		if responsePartIsBlank(part) {
			continue
		}
		kept = append(kept, part)
	}
	if len(kept) == 0 {
		return nil, false
	}
	if len(kept) == len(item.Content) {
		return raw, true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, true
	}
	content, err := json.Marshal(kept)
	if err != nil {
		return raw, true
	}
	fields["content"] = content
	out, err := json.Marshal(fields)
	if err != nil {
		return raw, true
	}
	return out, true
}

func responsePartIsBlank(raw json.RawMessage) bool {
	var part struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL string `json:"image_url"`
	}
	if json.Unmarshal(raw, &part) != nil {
		return false
	}
	switch part.Type {
	case "output_text", "text", "summary_text", "input_text", "refusal":
		return strings.TrimSpace(part.Text) == "" && part.ImageURL == ""
	default:
		return false
	}
}

func quarantineResponseItem(raw json.RawMessage) json.RawMessage {
	var item responseOutputItem
	if json.Unmarshal(raw, &item) != nil || item.Type != "function_call" {
		return raw
	}
	arguments := string(responseArgumentBytes(item.Arguments))
	if _, err := decodeResponseArguments(arguments); err == nil {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	envelope, _ := json.Marshal(message.MalformedArgs(arguments))
	fields["arguments"], _ = json.Marshal(string(envelope))
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

type responseIncompleteError struct{ reason string }

func (e *responseIncompleteError) Error() string {
	return fmt.Sprintf("responses: incomplete response (%s)", safeResponseReason(e.reason))
}

func (e *responseIncompleteError) DiagnosticCode() string {
	switch e.reason {
	case "max_output_tokens", "content_filter", "steered":
		return e.reason
	default:
		return "incomplete"
	}
}
