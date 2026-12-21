package openaichat

import (
	"encoding/json"
	"fmt"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/provider"
)

type chatRequest struct {
	Model         string            `json:"model"`
	Messages      []json.RawMessage `json:"messages"`
	Tools         []chatTool        `json:"tools,omitempty"`
	Stream        bool              `json:"stream"`
	StreamOptions *streamOptions    `json:"stream_options,omitempty"`
	MaxTokens     int               `json:"max_completion_tokens,omitempty"`

	CacheControl *cacheControl `json:"cache_control,omitempty"`

	SessionID      string `json:"session_id,omitempty"`
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type cacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []toolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

type contentPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text,omitempty"`
	ImageURL     *imageURL     `json:"image_url,omitempty"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Index    *int         `json:"index,omitempty"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatTool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	Details          struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u chatUsage) toIR() *message.Usage {
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return nil
	}
	input := u.PromptTokens - u.Details.CachedTokens - u.Details.CacheWriteTokens
	if input < 0 {
		input = 0
	}
	return &message.Usage{
		InputTokens:      input,
		OutputTokens:     u.CompletionTokens,
		CacheReadTokens:  u.Details.CachedTokens,
		CacheWriteTokens: u.Details.CacheWriteTokens,
	}
}

func textContent(text string, blocks bool) (json.RawMessage, error) {
	if !blocks {
		return json.Marshal(text)
	}
	return json.Marshal([]contentPart{{Type: "text", Text: text}})
}

func stampLeafCache(m *chatMessage, cc *cacheControl) bool {
	if m == nil || len(m.Content) == 0 {
		return false
	}
	var parts []contentPart
	if err := json.Unmarshal(m.Content, &parts); err != nil || len(parts) == 0 {
		return false
	}
	parts[len(parts)-1].CacheControl = cc
	raw, err := json.Marshal(parts)
	if err != nil {
		return false
	}
	m.Content = raw
	return true
}

func encodeMessage(msg message.Message, blocks bool, reminders []string) ([]chatMessage, error) {
	switch msg.Role {
	case message.RoleInput:
		var text string
		var results []chatMessage
		spoke := false
		lastResult, lastBody := -1, ""
		for _, c := range msg.Content {
			switch c.Type {
			case message.ContentProse:
				if r := provider.SenderReminder(c.Sender); r != "" && c.Text != "" {
					text = joinText(text, r)
				}
				text = joinText(text, provider.HandsFreeLabel(c))
				text = joinText(text, provider.Prose(c.Text))
				spoke = spoke || c.Text != ""
			case message.ContentToolResult:
				body := c.Text
				if c.IsError && body == "" {
					body = "tool failed"
				}
				content, err := textContent(body, blocks)
				if err != nil {
					return nil, err
				}
				results = append(results, chatMessage{
					Role:       "tool",
					ToolCallID: c.ToolCallID,
					Content:    content,
				})
				lastResult, lastBody = len(results)-1, body
			case message.ContentImage:
				spoke = true
				parts := []contentPart{{
					Type:     "image_url",
					ImageURL: &imageURL{URL: dataURL(c.MimeType, c.Data)},
				}}
				raw, err := json.Marshal(parts)
				if err != nil {
					return nil, err
				}
				results = append(results, chatMessage{Role: "user", Content: raw})
			}
		}
		if !spoke && lastResult >= 0 && len(reminders) > 0 {
			body := lastBody
			for _, r := range reminders {
				body = joinText(body, r)
			}
			content, err := textContent(body, blocks)
			if err != nil {
				return nil, err
			}
			results[lastResult].Content = content
			reminders = nil
		}
		for _, r := range reminders {
			text = joinText(text, r)
		}
		out := results
		if text != "" {
			content, err := textContent(text, blocks)
			if err != nil {
				return nil, err
			}
			out = append(out, chatMessage{Role: "user", Content: content})
		}
		return out, nil

	case message.RoleOutput:
		var text string
		var calls []toolCall
		for _, c := range msg.Content {
			switch c.Type {
			case message.ContentProse:
				text = joinText(text, c.Text)
			case message.ContentToolInvoke:
				args := "{}"
				if c.Arguments != nil {
					b, err := json.Marshal(c.Arguments)
					if err != nil {
						return nil, fmt.Errorf("marshal tool arguments: %w", err)
					}
					args = string(b)
				}
				calls = append(calls, toolCall{
					ID:       c.ToolCallID,
					Type:     "function",
					Function: functionCall{Name: c.ToolName, Arguments: args},
				})
			}
		}
		if text == "" && len(calls) == 0 {
			return nil, nil
		}
		m := chatMessage{Role: "assistant", ToolCalls: calls}
		if text != "" {
			content, err := textContent(text, blocks)
			if err != nil {
				return nil, err
			}
			m.Content = content
		}
		return []chatMessage{m}, nil

	case message.RoleSystemInterrupt:
		var out []chatMessage
		for _, c := range msg.Content {
			if c.Type != message.ContentInterrupt {
				continue
			}
			body := c.Text
			if body == "" {
				body = "interrupted"
			}
			content, err := textContent(body, blocks)
			if err != nil {
				return nil, err
			}
			out = append(out, chatMessage{Role: "tool", ToolCallID: c.ToolCallID, Content: content})
		}
		return out, nil

	case message.RoleSystem:
		var text string
		for _, c := range msg.Content {
			if c.Type == message.ContentProse {
				text = joinText(text, c.Text)
			}
		}
		if text == "" {
			return nil, nil
		}
		content, err := textContent(text, blocks)
		if err != nil {
			return nil, err
		}
		return []chatMessage{{Role: "system", Content: content}}, nil
	}
	return nil, nil
}

func joinText(acc, add string) string {
	if add == "" {
		return acc
	}
	if acc == "" {
		return add
	}
	return acc + "\n\n" + add
}

func dataURL(mime, data string) string {
	if mime == "" {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + data
}

func systemMessage(snapshot form.Snapshot, blocks bool) (*chatMessage, error) {
	text := readCredo(snapshot)
	if text == "" {
		return nil, nil
	}
	content, err := textContent(text, blocks)
	if err != nil {
		return nil, err
	}
	return &chatMessage{Role: "system", Content: content}, nil
}

func readCredo(snapshot form.Snapshot) string {
	raw, ok := snapshot.Get("system.credo")
	if !ok {
		return ""
	}
	var env struct {
		Content     string `json:"content,omitempty"`
		Frontmatter string `json:"frontmatter,omitempty"`
	}
	if json.Unmarshal(raw, &env) == nil && (env.Content != "" || env.Frontmatter != "") {
		if env.Content != "" {
			return env.Content
		}
		return env.Frontmatter
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func projectTools(tools []provider.Tool) []chatTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]chatTool, len(tools))
	for i, t := range tools {
		out[i] = chatTool{
			Type: "function",
			Function: toolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Parameters,
			},
		}
	}
	return out
}

func markRequest(req *chatRequest, policy provider.CachePolicy, plan provider.MarkPlan, caps provider.CacheCaps) int {
	if policy.Off() || !plan.Marking() {
		return 0
	}
	cc := &cacheControl{Type: policy.Type}
	if caps.TTL {
		cc.TTL = policy.TTL
	}
	if plan.TopLevel {
		req.CacheControl = cc
		return 0
	}

	budget := caps.MaxMarkers
	if budget > provider.AutoCacheBreakpoints {
		budget = provider.AutoCacheBreakpoints
	}
	marks := 0
	if budget > 0 && len(req.Messages) > 0 {
		if m := rowChat(req.Messages[0]); m.Role == "system" && stampLeafRow(&req.Messages[0], cc) {
			budget--
			marks++
		}
	}
	if !plan.Tail || budget <= 0 {
		return marks
	}
	if n := len(req.Messages); n > 0 {
		if m := rowChat(req.Messages[n-1]); m.Role != "system" && stampLeafRow(&req.Messages[n-1], cc) {
			marks++
		}
	}
	return marks
}

func rowChat(row json.RawMessage) chatMessage {
	var m chatMessage
	_ = json.Unmarshal(row, &m)
	return m
}

func stampLeafRow(row *json.RawMessage, cc *cacheControl) bool {
	m := rowChat(*row)
	if !stampLeafCache(&m, cc) {
		return false
	}
	stamped, err := json.Marshal(m)
	if err != nil {
		return false
	}
	*row = stamped
	return true
}

func countCacheMarkers(req chatRequest) int {
	n := 0
	if req.CacheControl != nil {
		n++
	}
	for _, row := range req.Messages {
		var parts []contentPart
		if json.Unmarshal(rowChat(row).Content, &parts) != nil {
			continue
		}
		for _, p := range parts {
			if p.CacheControl != nil {
				n++
			}
		}
	}
	return n
}

func guideTail(req *chatRequest, text string) {
	n := len(req.Messages)
	if n == 0 {
		return
	}
	m := rowChat(req.Messages[n-1])
	if m.Role != "user" && m.Role != "tool" {
		return
	}
	var body string
	if json.Unmarshal(m.Content, &body) == nil {
		raw, err := json.Marshal(joinText(body, text))
		if err != nil {
			return
		}
		m.Content = raw
	} else {
		var parts []contentPart
		if json.Unmarshal(m.Content, &parts) != nil {
			return
		}
		raw, err := json.Marshal(append(parts, contentPart{Type: "text", Text: text}))
		if err != nil {
			return
		}
		m.Content = raw
	}
	guided, err := json.Marshal(m)
	if err != nil {
		return
	}
	req.Messages[n-1] = guided
}
