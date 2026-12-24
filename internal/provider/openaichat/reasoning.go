package openaichat

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/provider"
)

type proseOrChunks struct {
	Text     string
	Thinking string
}

func (c *proseOrChunks) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		c.Text = text
		return nil
	}
	var chunks []struct {
		Type     string        `json:"type"`
		Text     string        `json:"text"`
		Thinking proseOrChunks `json:"thinking"`
	}
	if json.Unmarshal(raw, &chunks) != nil {
		return nil
	}
	for _, chunk := range chunks {
		switch chunk.Type {
		case "text":
			c.Text += chunk.Text
		case "thinking":
			c.Thinking += chunk.Thinking.Text
		}
	}
	return nil
}

type reasoningDetail map[string]json.RawMessage

func (d reasoningDetail) text(key string) string {
	var s string
	_ = json.Unmarshal(d[key], &s)
	return s
}

func (d reasoningDetail) readable() string { return d.text("text") + d.text("summary") }

func (d reasoningDetail) continuedBy(next reasoningDetail) bool {
	kind := next.text("type")
	return (kind == "reasoning.text" || kind == "reasoning.summary") &&
		d.text("type") == kind && string(d["index"]) == string(next["index"])
}

func (d reasoningDetail) extend(next reasoningDetail) {
	for key, value := range next {
		if key == "text" || key == "summary" {
			value, _ = json.Marshal(d.text(key) + next.text(key))
		}
		if string(value) != "null" {
			d[key] = value
		}
	}
}

type reasoningDelta struct {
	ReasoningContent proseOrChunks   `json:"reasoning_content"`
	Reasoning        proseOrChunks   `json:"reasoning"`
	ReasoningText    proseOrChunks   `json:"reasoning_text"`
	ReasoningOpaque  proseOrChunks   `json:"reasoning_opaque"`
	ReasoningDetails json.RawMessage `json:"reasoning_details"`
}

type reasoning struct {
	Shown   string
	Content string
	Plain   string
	Copilot string
	Opaque  string
	Chunks  string
	Details []reasoningDetail
}

func (r *reasoning) take(d reasoningDelta, chunks string) string {
	r.Content += d.ReasoningContent.Text
	r.Plain += d.Reasoning.Text
	r.Copilot += d.ReasoningText.Text
	r.Chunks += chunks
	r.Opaque = cmp.Or(d.ReasoningOpaque.Text, r.Opaque)
	shown := cmp.Or(d.ReasoningContent.Text, d.Reasoning.Text, d.ReasoningText.Text, chunks, r.takeDetails(d.ReasoningDetails))
	r.Shown += shown
	return shown
}

func (r *reasoning) takeDetails(raw json.RawMessage) string {
	var details []reasoningDetail
	if len(raw) == 0 || json.Unmarshal(raw, &details) != nil {
		return ""
	}
	var readable string
	for _, next := range details {
		if next == nil {
			continue
		}
		readable += next.readable()
		if n := len(r.Details); n > 0 && r.Details[n-1].continuedBy(next) {
			r.Details[n-1].extend(next)
			continue
		}
		r.Details = append(r.Details, next)
	}
	return readable
}

func (a assembled) returnReasoningWith(m *chatMessage) error {
	r := a.Reasoning
	for i := range m.ToolCalls {
		for _, call := range a.ToolCalls {
			if call.ID == m.ToolCalls[i].ID {
				m.ToolCalls[i].ExtraContent = call.ExtraContent
			}
		}
	}
	m.ReasoningText, m.ReasoningOpaque = r.Copilot, r.Opaque
	if r.Content != "" {
		m.ReasoningContent = &r.Content
	}
	m.ReasoningDetails = r.Details
	if r.Content == "" && len(r.Details) == 0 {
		m.Reasoning = r.Plain
	}
	if r.Chunks == "" {
		return nil
	}
	parts := []contentPart{{Type: "thinking", Thinking: []contentPart{{Type: "text", Text: r.Chunks}}}}
	if a.Text != "" {
		parts = append(parts, contentPart{Type: "text", Text: a.Text})
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	m.Content = raw
	return nil
}

func (m chatMessage) carriesReasoning() bool {
	return (m.ReasoningContent != nil && *m.ReasoningContent != "") || m.Reasoning != "" || len(m.ReasoningDetails) > 0 ||
		m.ReasoningText != "" || m.ReasoningOpaque != "" ||
		slices.ContainsFunc(m.thinkingParts(), isThinkingPart)
}

func isThinkingPart(p contentPart) bool { return p.Type == "thinking" }

func (m chatMessage) thinkingParts() []contentPart {
	var parts []contentPart
	if json.Unmarshal(m.Content, &parts) != nil || !slices.ContainsFunc(parts, isThinkingPart) {
		return nil
	}
	return parts
}

func (m chatMessage) withoutReasoning(blocks bool) chatMessage {
	m.ReasoningContent, m.Reasoning, m.ReasoningDetails = nil, "", nil
	m.ReasoningText, m.ReasoningOpaque = "", ""
	if parts := m.thinkingParts(); parts != nil {
		m.Content = nil
		if parts = slices.DeleteFunc(parts, isThinkingPart); len(parts) > 0 {
			m.Content, _ = textContent(parts[0].Text, blocks)
		}
	}
	return m
}

func (m chatMessage) withReasoningAsContent() chatMessage {
	thought := m.Reasoning
	if thought == "" {
		for _, d := range m.ReasoningDetails {
			thought += d.readable()
		}
	}
	if thought != "" {
		m.Reasoning, m.ReasoningDetails = "", nil
	}
	m.ReasoningContent = &thought
	return m
}

func (m chatMessage) carriesSignedCall() bool {
	return slices.ContainsFunc(m.ToolCalls, func(c toolCall) bool { return len(c.ExtraContent) > 0 })
}

func (m chatMessage) carriesState() bool {
	return m.ReasoningContent != nil || m.carriesReasoning() || m.carriesSignedCall()
}

func (m chatMessage) withoutState(blocks bool) chatMessage {
	for i := range m.ToolCalls {
		m.ToolCalls[i].ExtraContent = nil
	}
	return m.withoutReasoning(blocks)
}

type reasoningHistory int

const (
	historyAsGiven reasoningHistory = iota
	historyAsContent
	historyLeftOut
	historyNeverSent
)

type reasoningHabit struct {
	refusedEffort string
	history       reasoningHistory
}

func (h reasoningHabit) shape(req chatRequest, blocks bool) chatRequest {
	if req.ReasoningEffort == h.refusedEffort || h.history == historyNeverSent {
		req.ReasoningEffort = ""
	}
	if h.history == historyAsGiven {
		return req
	}
	rows := slices.Clone(req.Messages)
	for i, row := range rows {
		m := rowChat(row)
		switch {
		case m.Role != "assistant":
			continue
		case h.history == historyAsContent && m.ReasoningContent == nil:
			m = m.withReasoningAsContent()
		case h.history == historyLeftOut && m.carriesReasoning():
			m = m.withoutReasoning(blocks)
		case h.history == historyNeverSent && m.carriesState():
			m = m.withoutState(blocks)
		default:
			continue
		}
		if raw, err := json.Marshal(m); err == nil {
			rows[i] = raw
		}
	}
	req.Messages = rows
	return req
}

func (r chatRequest) anyMessage(is func(chatMessage) bool) bool {
	return slices.ContainsFunc(r.Messages, func(row json.RawMessage) bool { return is(rowChat(row)) })
}

func (h reasoningHabit) afterRefusal(req chatRequest, status int, body []byte) (reasoningHabit, string) {
	if !provider.RefusesTheRequest(status) {
		return h, ""
	}
	said := strings.ToLower(string(body))
	says := func(words ...string) bool { return containsAny(said, words...) }
	switch {
	case h.history == historyAsGiven && says("reasoning_content") && says("passed back", "pass back", "missing"):
		h.history = historyAsContent
		return h, "the model wants earlier reasoning as reasoning_content: sending it there, empty where there is none"
	case req.ReasoningEffort != "" && says("reasoning_effort", "reasoning effort", "reasoning.effort"):
		h.refusedEffort = req.ReasoningEffort
		return h, "the model refuses the effort: leaving it out"
	case h.history == historyAsGiven && says("reasoning", "thinking") && req.anyMessage(chatMessage.carriesReasoning):
		h.history = historyLeftOut
		return h, "the model refuses the earlier reasoning: leaving it out"
	case req.ReasoningEffort != "" && says("reasoning", "thinking"):
		h.refusedEffort = req.ReasoningEffort
		return h, "the model refuses to be asked for reasoning: leaving the effort out"
	}
	return h, ""
}

type refusalNames struct {
	Param any `json:"param"`
	Code  any `json:"code"`
	Type  any `json:"type"`
}

func (n refusalNames) anotherCause() bool {
	param, _ := n.Param.(string)
	code, _ := n.Code.(string)
	kind, _ := n.Type.(string)
	return param != "" && !containsAny(param, "messages", "reasoning", "thinking", "extra_content") ||
		containsAny(code+" "+kind, "context_length", "not_found", "quota", "billing", "rate_limit", "access",
			"permission", "auth", "api_key", "content_filter", "content_policy", "unsupported_capability")
}

func containsAny(s string, words ...string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s, w) })
}

func mayBeOverReasoning(req chatRequest, status int, body []byte) bool {
	if !provider.RefusesTheRequest(status) {
		return false
	}
	var said struct {
		refusalNames
		Error refusalNames `json:"error"`
	}
	_ = json.Unmarshal(body, &said)
	if said.anotherCause() || said.Error.anotherCause() {
		return false
	}
	if req.anyMessage(chatMessage.carriesSignedCall) {
		return true
	}
	if containsAny(strings.ToLower(string(body)), "reasoning", "thinking") {
		return false
	}
	return req.ReasoningEffort != "" || req.anyMessage(chatMessage.carriesState)
}

func (p *Provider) reasoningHabitOf(model string) reasoningHabit {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.habits[model]
}

func (p *Provider) rememberHabit(model string, h reasoningHabit) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.habits == nil {
		p.habits = map[string]reasoningHabit{}
	}
	p.habits[model] = h
}

func (p *Provider) logHeal(model string, status int, why string) {
	slog.Warn("openaichat "+why, "route", p.Route.Name, "model", model, "status", status)
}

func effortOf(snap form.Snapshot) string {
	if v := snap.Lookup(provider.ThinkingEffortKey); v != nil {
		return strings.TrimSpace(*v)
	}
	return ""
}
