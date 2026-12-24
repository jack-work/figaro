package openaichat

import (
	"cmp"
	"encoding/json"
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

func effortOf(snap form.Snapshot) string {
	if v := snap.Lookup(provider.ThinkingEffortKey); v != nil {
		return strings.TrimSpace(*v)
	}
	return ""
}
