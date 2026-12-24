package openaichat

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"net/http"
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
		readable += next.text("text") + next.text("summary")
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

func (m chatMessage) withoutReasoning() chatMessage {
	m.ReasoningContent, m.Reasoning, m.ReasoningDetails = nil, "", nil
	m.ReasoningText, m.ReasoningOpaque = "", ""
	if parts := m.thinkingParts(); parts != nil {
		m.Content = nil
		if parts = slices.DeleteFunc(parts, isThinkingPart); len(parts) > 0 {
			m.Content, _ = json.Marshal(parts)
		}
	}
	return m
}

type reasoningHistory int

const (
	historyAsGiven reasoningHistory = iota
	historyGapsEmpty
	historyLeftOut
)

type reasoningHabit struct {
	refusedEffort string
	history       reasoningHistory
}

func (h reasoningHabit) shape(req chatRequest) chatRequest {
	if req.ReasoningEffort == h.refusedEffort {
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
		case h.history == historyGapsEmpty && m.ReasoningContent == nil:
			m.ReasoningContent = new(string)
		case h.history == historyLeftOut && m.carriesReasoning():
			m = m.withoutReasoning()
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

func (h reasoningHabit) afterRefusal(req chatRequest, status int, body []byte) (reasoningHabit, string) {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return h, ""
	}
	said := strings.ToLower(string(body))
	says := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(said, w) })
	}
	carried := func() bool {
		return slices.ContainsFunc(req.Messages, func(row json.RawMessage) bool { return rowChat(row).carriesReasoning() })
	}
	switch {
	case h.history == historyAsGiven && says("reasoning_content") && says("passed back", "pass back", "missing"):
		h.history = historyGapsEmpty
		return h, "earlier reasoning is missing from this conversation: sending it as empty"
	case req.ReasoningEffort != "" && says("reasoning_effort", "reasoning effort", "reasoning.effort"):
		h.refusedEffort = req.ReasoningEffort
		return h, "the model refuses the effort: leaving it out"
	case h.history == historyAsGiven && says("reasoning", "thinking") && carried():
		h.history = historyLeftOut
		return h, "the model refuses the earlier reasoning: leaving it out"
	case req.ReasoningEffort != "" && says("reasoning", "thinking"):
		h.refusedEffort = req.ReasoningEffort
		return h, "the model refuses to be asked for reasoning: leaving the effort out"
	}
	return h, ""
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

func (p *Provider) logHeal(model, why string, refusal error) {
	slog.Warn("openaichat "+why, "route", p.Route.Name, "model", model, "err", refusal)
}

func effortOf(snap form.Snapshot) string {
	if v := snap.Lookup(provider.ThinkingEffortKey); v != nil {
		return strings.TrimSpace(*v)
	}
	return ""
}
