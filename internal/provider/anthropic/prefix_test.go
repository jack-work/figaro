package anthropic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type prefixAct struct {
	Name      string       `json:"name"`
	Only      string       `json:"only"`
	MaxImages int          `json:"max_images"`
	Pinned    bool         `json:"pinned"`
	Shrinks   bool         `json:"shrinks"`
	Steps     []prefixStep `json:"steps"`
}

// A step first changes something, then sends. Each answer is one request:
// "end" and "tool" think first, "blank" writes an empty text block before it
// thinks, "cut" ends in the middle of its text, "stopped" cuts the turn with
// its tool call open and sends nothing. Refused is the request of the step
// that the vendor refuses, from 1. Figaro then sends it again without any
// thinking, unless the route is pinned. Thinking is how many thinking blocks
// the last request of the step carries: rows that lose it unseen show there.
// Says is what that request must hold, so that a change is known to be sent.
type prefixStep struct {
	On           string                     `json:"on"`
	Fork         string                     `json:"fork"`
	ForkAt       int                        `json:"fork_at"`
	Fresh        string                     `json:"fresh"`
	Set          map[string]json.RawMessage `json:"set"`
	SetInTurn    map[string]json.RawMessage `json:"set_in_turn"`
	Study        string                     `json:"study"`
	StudyInTurn  string                     `json:"study_in_turn"`
	ToolText     string                     `json:"tool_text"`
	AddTool      string                     `json:"add_tool"`
	Token        string                     `json:"token"`
	Restart      bool                       `json:"restart"`
	Rebuild      bool                       `json:"rebuild"`
	DropGuidance bool                       `json:"drop_guidance"`
	Prompt       *message.Content           `json:"prompt"`
	Image        int                        `json:"image"`
	Steering     bool                       `json:"steering"`
	ResultBytes  int                        `json:"result_bytes"`
	Answers      []string                   `json:"answers"`
	Refused      int                        `json:"refused"`
	Thinking     *int                       `json:"thinking"`
	Says         []string                   `json:"says"`
}

const refusedPrefix = "The block is bound to a different conversation."

const geminiSeal = "sealed by gemini"

// The vendor's check, from its page preserved-thinking/prefix-checks: a
// thinking block holds a fingerprint of system, tools and everything before
// it, and the thinking block it followed. Cache markers, key order and the
// text of thinking blocks do not count. The first block sent may follow any.
type prefixVendor struct {
	t       *testing.T
	answer  string
	answers int
	sent    [][]byte
	refused int
	reply   func(raw []byte) (status int, body string)
}

type prefixSignature struct {
	Prefix string `json:"prefix"`
	After  string `json:"after"`
}

type prefixRequest struct {
	Model    string           `json:"model"`
	System   any              `json:"system"`
	Tools    any              `json:"tools"`
	Messages []map[string]any `json:"messages"`
}

func isThinking(b any) bool {
	m, _ := b.(map[string]any)
	return m["type"] == "thinking" || m["type"] == "redacted_thinking"
}

func withoutCacheMarks(v any) any {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "cache_control")
		for _, e := range x {
			withoutCacheMarks(e)
		}
	case []any:
		for _, e := range x {
			withoutCacheMarks(e)
		}
	}
	return v
}

func withoutThinking(blocks []any) []any {
	said := []any{}
	for _, b := range blocks {
		if !isThinking(b) {
			said = append(said, b)
		}
	}
	return said
}

func (r prefixRequest) fingerprint(messages int, blocks []any) string {
	before := []any{}
	for _, m := range r.Messages[:messages] {
		said := map[string]any{}
		for k, v := range m {
			said[k] = v
		}
		content, _ := m["content"].([]any)
		said["content"] = withoutThinking(content)
		before = append(before, said)
	}
	raw, _ := json.Marshal([]any{r.System, r.Tools, before, withoutThinking(blocks)})
	return digest(string(raw))
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func (r prefixRequest) check() (last, bad string) {
	for i, m := range r.Messages {
		content, _ := m["content"].([]any)
		for j, b := range content {
			if !isThinking(b) {
				continue
			}
			signature, _ := b.(map[string]any)["signature"].(string)
			var signed prefixSignature
			if json.Unmarshal([]byte(signature), &signed) != nil {
				continue
			}
			if signed.Prefix != r.fingerprint(i, content[:j]) || last != "" && signed.After != digest(last) {
				return last, fmt.Sprintf("messages.%d.content.%d", i, j)
			}
			last = signature
		}
	}
	return last, ""
}

func (r prefixRequest) sealedByAnother() string {
	for i, m := range r.Messages {
		content, _ := m["content"].([]any)
		for j, b := range content {
			if block, _ := b.(map[string]any); isThinking(b) && block["signature"] == geminiSeal {
				return fmt.Sprintf("messages.%d.content.%d", i, j)
			}
		}
	}
	return ""
}

func (v *prefixVendor) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	v.sent = append(v.sent, raw)
	if v.reply != nil {
		status, body := v.reply(raw)
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	var r prefixRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		v.t.Fatalf("the request is no JSON: %v", err)
	}
	withoutCacheMarks(r.System)
	withoutCacheMarks(r.Tools)
	open := map[any]bool{}
	for _, m := range r.Messages {
		withoutCacheMarks(m)
		content, _ := m["content"].([]any)
		for _, b := range content {
			block := b.(map[string]any)
			if text, ok := block["text"].(string); ok && text == "" {
				v.t.Errorf("an empty text block was sent, which the vendor refuses: %s", raw)
			}
			switch block["type"] {
			case "tool_use":
				open[block["id"]] = true
			case "tool_result":
				delete(open, block["tool_use_id"])
			}
		}
	}
	if len(open) > 0 {
		v.t.Errorf("tool calls %v have no result: %s", open, raw)
	}
	gemini := strings.Contains(r.Model, "gemini")
	if at := r.sealedByAnother(); at != "" && !gemini {
		v.refused++
		body := fmt.Sprintf("{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"%s: Invalid `signature` in `thinking` block\"}}", at)
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	binds := strings.Contains(r.Model, "-5-6") || strings.Contains(r.Model, "-5-5")
	last, bad := r.check()
	if binds && bad != "" {
		v.refused++
		body := fmt.Sprintf("{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"%s: Invalid `signature` in `thinking` block. %s Remove the block, or set `thinking.block_binding.prefix_mismatch_behavior` to \\\"drop_block\\\".\"}}", bad, refusedPrefix)
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	v.answers++
	var blocks []nativeBlock
	if v.answer == "blank" {
		blocks = append(blocks, nativeBlock{Type: "text"})
	}
	signature := "unbound"
	if gemini {
		signature = geminiSeal
	}
	if binds {
		var before []any
		for range blocks {
			before = append(before, map[string]any{"type": "text", "text": ""})
		}
		after := ""
		if last != "" {
			after = digest(last)
		}
		signed, _ := json.Marshal(prefixSignature{Prefix: r.fingerprint(len(r.Messages), before), After: after})
		signature = string(signed)
	}
	blocks = append(blocks, nativeBlock{Type: "thinking", Thinking: fmt.Sprintf("thought %d", v.answers), Signature: signature})
	stop := "end_turn"
	if v.answer == "tool" {
		stop = "tool_use"
		blocks = append(blocks, nativeBlock{Type: "tool_use", ID: fmt.Sprintf("toolu_%d", v.answers), Name: "bash"})
	} else {
		blocks = append(blocks, nativeBlock{Type: "text", Text: fmt.Sprintf("answer %d", v.answers)})
	}
	stream := streamed(blocks, stop)
	if v.answer == "cut" {
		stream, _, _ = strings.Cut(stream, "event: message_delta")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream)), Request: req}, nil
}

func streamed(blocks []nativeBlock, stop string) string {
	var b strings.Builder
	event := func(name string, data any) {
		raw, _ := json.Marshal(data)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", name, raw)
	}
	event("message_start", map[string]any{"message": map[string]any{}})
	for i, block := range blocks {
		event("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": block.Type, "id": block.ID, "name": block.Name, "data": block.Data}})
		delta := func(kind, field, value string) {
			if value != "" {
				event("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": kind, field: value}})
			}
		}
		delta("text_delta", "text", block.Text)
		delta("thinking_delta", "thinking", block.Thinking)
		delta("signature_delta", "signature", block.Signature)
		if block.Type == "tool_use" {
			delta("input_json_delta", "partial_json", `{"command":"date"}`)
		}
		event("content_block_stop", map[string]any{"index": i})
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 1}})
	event("message_stop", map[string]any{})
	return b.String()
}

type prefixFigaro struct {
	id      string
	a       *Anthropic
	token   string
	tools   []provider.Tool
	lts     []uint64
	openIDs []string
	memory  provider.RowsMemory
}

func (f *prefixFigaro) Resolve() (string, error) { return f.token, nil }
func (f *prefixFigaro) Invalidate(string) error  { return nil }

func rigTool(name, text string) provider.Tool {
	return provider.Tool{Name: name, Description: text, Parameters: map[string]any{"type": "object"}}
}

type prefixRig struct {
	t       *testing.T
	act     prefixAct
	routed  bool
	dir     string
	be      *store.XwalBackend
	vendor  *prefixVendor
	figaros map[string]*prefixFigaro
	studied string
}

func newPrefixRig(t *testing.T, act prefixAct, routed bool) *prefixRig {
	t.Helper()
	r := &prefixRig{t: t, act: act, routed: routed, dir: t.TempDir(), vendor: &prefixVendor{t: t}, figaros: map[string]*prefixFigaro{}}
	r.open()
	t.Cleanup(func() { _ = r.be.Close() })
	r.born("one")
	return r
}

func (r *prefixRig) open() {
	r.t.Helper()
	be, err := store.NewXwalBackend(r.dir, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	r.be = be
	for _, f := range r.figaros {
		r.provide(f)
	}
}

func (r *prefixRig) provide(f *prefixFigaro) {
	r.t.Helper()
	templates, err := form.LoadDefaultTemplates()
	if err != nil {
		r.t.Fatal(err)
	}
	f.a, err = New(provider.Knobs{MaxTokens: 64}, f, func(id string) (arialog.Log[[]json.RawMessage], error) {
		return r.be.OpenTranslator(id, providerName)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	f.a.Templates = templates
	f.a.Route = provider.AnthropicDirect()
	f.a.Route.BaseURL = "http://vendor.invalid/v1"
	f.a.HTTPClient = &http.Client{Transport: r.vendor}
	r.be.AddTranslatorEncoders(provider.NewOnAppend(f.a.TranslatorChannel(), f.a.EncodeMessage, f.a.Fingerprint,
		func(id string) provider.Form { return figaro.BoundFormAccessorFor(r.be, id) },
		func(id string) map[string]provider.Form { return figaro.StudyAccessorsFor(r.be, id) },
		func(id string) (arialog.Log[[]json.RawMessage], error) { return r.be.OpenTranslator(id, providerName) }))
}

func (r *prefixRig) fork(parent string, at uint64, name string) string {
	r.t.Helper()
	raw, _ := json.Marshal(name)
	id, _, err := r.be.ForkWith(parent, at, form.Build(form.Snapshot{}, map[string]json.RawMessage{"aria_id": raw}, nil))
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *prefixRig) born(name string) {
	r.t.Helper()
	f := &prefixFigaro{id: r.fork("", 0, name), token: "tok", tools: []provider.Tool{rigTool("bash", "runs a command")}}
	r.provide(f)
	r.figaros[name] = f
	r.set(f, map[string]json.RawMessage{
		"system.credo":           json.RawMessage(`"you are figaro"`),
		"system.model":           json.RawMessage(`"claude-opus-5-6"`),
		"system.thinking_effort": json.RawMessage(`"high"`),
		"mantra":                 json.RawMessage(`"first task"`),
	})
}

func (r *prefixRig) set(f *prefixFigaro, keys map[string]json.RawMessage) {
	r.t.Helper()
	if len(keys) == 0 {
		return
	}
	if _, err := r.be.ApplyFormPrivileged(f.id, form.Build(r.bound(f), keys, nil)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *prefixRig) bound(f *prefixFigaro) form.Snapshot {
	r.t.Helper()
	snap, err := r.be.FormState(f.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return snap
}

func (r *prefixRig) study(f *prefixFigaro, brief string) {
	r.t.Helper()
	if brief == "" {
		return
	}
	raw, _ := json.Marshal(brief)
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": raw}, nil)
	if r.studied == "" {
		id, _, err := r.be.CreateForm("", patch)
		if err != nil {
			r.t.Fatal(err)
		}
		decl, err := r.be.StudyForm(f.id, id, nil)
		if err != nil {
			r.t.Fatal(err)
		}
		r.be.SetObservedForms(f.id, decl.Studies)
		r.studied = id
		return
	}
	at, err := r.be.ApplyForm(r.studied, patch)
	if err != nil {
		r.t.Fatal(err)
	}
	copied, err := r.be.Libretto(r.studied)
	if err != nil {
		r.t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); copied.At() < at; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatal("the studied form never reached its copy")
		}
	}
}

func (r *prefixRig) log(f *prefixFigaro) arialog.Log[message.Message] {
	r.t.Helper()
	log, err := r.be.OpenFigIR(f.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return log
}

func (r *prefixRig) rows(f *prefixFigaro) arialog.Log[[]json.RawMessage] {
	r.t.Helper()
	rows, err := r.be.OpenTranslator(f.id, providerName)
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *prefixRig) dropGuidance(f *prefixFigaro) {
	r.t.Helper()
	rows := r.rows(f)
	kept := slices.Clone(rows.Read())
	for i, e := range kept {
		kept[i].Payload = slices.Clone(e.Payload)
		for j, raw := range e.Payload {
			m := rowMessage(raw)
			said := slices.DeleteFunc(m.Content, func(b nativeBlock) bool { return strings.Contains(b.Text, "hands-free-reply") })
			if len(said) == len(m.Content) {
				continue
			}
			m.Content = said
			kept[i].Payload[j], _ = json.Marshal(m)
		}
	}
	err := rows.Clear()
	if err == nil {
		_, err = arialog.AppendBatch(rows, kept)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *prefixRig) record(f *prefixFigaro, m message.Message) uint64 {
	r.t.Helper()
	e, err := r.log(f).Append(arialog.Entry[message.Message]{Payload: m})
	if err != nil {
		r.t.Fatal(err)
	}
	f.lts = append(f.lts, e.LT)
	return e.LT
}

type prefixBus struct {
	recordingBus
	commit func(message.Message, provider.AssistantCache)
}

func (b *prefixBus) PushFigaro(m message.Message, cache ...provider.AssistantCache) {
	b.commit(m, cache[0])
}

func (r *prefixRig) send(f *prefixFigaro) error {
	r.t.Helper()
	bus := &prefixBus{commit: func(m message.Message, cache provider.AssistantCache) {
		lt := r.record(f, m)
		for _, c := range m.Content {
			if c.Type == message.ContentToolInvoke {
				f.openIDs = append(f.openIDs, c.ToolCallID)
			}
		}
		if _, err := r.rows(f).Append(arialog.Entry[[]json.RawMessage]{FigaroLT: lt, Payload: cache.Payload, Fingerprint: cache.Fingerprint}); err != nil {
			r.t.Fatal(err)
		}
	}}
	in := provider.SendInput{
		AriaID: f.id, FigLog: r.log(f), Snapshot: r.bound(f), MaxTokens: 64, Tools: f.tools,
		Form: figaro.BoundFormAccessorFor(r.be, f.id), Studies: figaro.StudyAccessorsFor(r.be, f.id),
		Images: provider.ImageLimits{MaxCount: r.act.MaxImages}, RowsMemory: &f.memory,
	}
	ctx := context.Background()
	if r.act.Pinned {
		ctx = provider.WithSingleAttempt(ctx)
	}
	if !r.routed {
		return f.a.Send(ctx, in, bus)
	}
	return f.a.SendWithTransport(ctx, in, bus, false, func(ctx context.Context, body *provider.RequestBody, _ http.Header) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://vendor.invalid/", nil)
		if err != nil {
			return nil, err
		}
		body.Attach(req)
		return r.vendor.RoundTrip(req)
	})
}

func (r *prefixRig) change(step prefixStep) *prefixFigaro {
	r.t.Helper()
	on := step.On
	if on == "" {
		on = "one"
	}
	f := r.figaros[on]
	switch {
	case step.Fork != "":
		at, kept := uint64(0), len(f.lts)
		if step.ForkAt > 0 {
			at, kept = f.lts[step.ForkAt-1], step.ForkAt
		}
		child := &prefixFigaro{id: r.fork(f.id, at, step.Fork), token: f.token, tools: f.tools, lts: slices.Clone(f.lts[:kept])}
		r.provide(child)
		r.figaros[step.Fork] = child
		f = child
	case step.Fresh != "":
		r.born(step.Fresh)
		f = r.figaros[step.Fresh]
	}
	if step.Restart {
		if err := r.be.Close(); err != nil {
			r.t.Fatal(err)
		}
		r.open()
		for _, awake := range r.figaros {
			awake.memory = provider.RowsMemory{}
		}
	}
	if step.Rebuild {
		if err := r.rows(f).Clear(); err != nil {
			r.t.Fatal(err)
		}
	}
	if step.DropGuidance {
		r.dropGuidance(f)
	}
	if step.ToolText != "" {
		f.tools = []provider.Tool{rigTool("bash", step.ToolText)}
	}
	if step.AddTool != "" {
		f.tools = append(slices.Clone(f.tools), rigTool(step.AddTool, "one more"))
	}
	if step.Token != "" {
		f.token = step.Token
	}
	r.set(f, step.Set)
	r.study(f, step.Study)
	return f
}

func (r *prefixRig) prompt(f *prefixFigaro, step prefixStep) {
	r.t.Helper()
	if step.Prompt == nil {
		return
	}
	said := *step.Prompt
	said.Type = message.ContentProse
	m := message.Message{Role: message.RoleInput, Steering: step.Steering, Content: []message.Content{said}}
	if step.Image > 0 {
		m.Content = append([]message.Content{message.ImageContent("image/png", noisyPNG(step.Image, step.Image*3/4))}, m.Content...)
	}
	r.record(f, m)
}

func (r *prefixRig) closeCalls(f *prefixFigaro, step prefixStep, stopped bool) {
	r.t.Helper()
	m := message.Message{Role: message.RoleInput}
	for _, id := range f.openIDs {
		if stopped {
			m.Role = message.RoleSystemInterrupt
			m.Content = append(m.Content, message.Content{Type: message.ContentInterrupt, ToolCallID: id, ToolName: "bash"})
			continue
		}
		m.Content = append(m.Content, message.ToolResultContent(id, "bash", "ran"+strings.Repeat(".", step.ResultBytes), false))
	}
	f.openIDs = nil
	r.record(f, m)
}

func (r *prefixRig) run() {
	r.t.Helper()
	for i, step := range r.act.Steps {
		f := r.change(step)
		r.prompt(f, step)
		for n, answer := range step.Answers {
			if n > 0 && len(f.openIDs) > 0 {
				r.set(f, step.SetInTurn)
				r.study(f, step.StudyInTurn)
				r.closeCalls(f, step, answer == "stopped")
			}
			if answer == "stopped" {
				break
			}
			sent, refused := len(r.vendor.sent), r.vendor.refused
			r.vendor.answer = answer
			err := r.send(f)
			bodies := r.vendor.sent[sent:]
			want := 0
			if step.Refused == n+1 {
				want = 1
			}
			if got := r.vendor.refused - refused; got != want {
				r.t.Fatalf("step %d, request %d: refused %d times, want %d\nerror: %v\nsent: %s", i+1, n+1, got, want, err, bytes.Join(bodies, []byte("\n")))
			}
			if want == 1 && r.act.Pinned {
				if len(bodies) != 1 || err == nil || !strings.Contains(err.Error(), refusedPrefix) || !strings.Contains(err.Error(), "the next turn leaves out the earlier thinking") {
					r.t.Fatalf("step %d, request %d: %d requests end with %v, want one, the refusal and what to do", i+1, n+1, len(bodies), err)
				}
				break
			}
			if _, cut := provider.AsStreamCut(err); cut && answer == "cut" {
				r.record(f, message.Message{Role: message.RoleOutput, StopReason: message.StopAborted, Content: []message.Content{message.TextContent("a part of it")}})
				continue
			}
			if err != nil {
				r.t.Fatalf("step %d, request %d: %v", i+1, n+1, err)
			}
			if want == 1 {
				r.sentAgainWithoutThinking(bodies, !step.DropGuidance)
			}
		}
		r.checkLast(i+1, step)
		if len(f.openIDs) > 0 {
			r.closeCalls(f, step, false)
		}
	}
}

func (r *prefixRig) checkLast(n int, step prefixStep) {
	r.t.Helper()
	last := r.vendor.sent[len(r.vendor.sent)-1]
	if step.Thinking == nil {
		r.t.Fatalf("step %d does not say how many thinking blocks its last request carries", n)
	}
	if got := bytes.Count(last, []byte(`"type":"thinking"`)); got != *step.Thinking {
		r.t.Errorf("step %d: %d thinking blocks in its last request, want %d: %s", n, got, *step.Thinking, last)
	}
	for _, text := range step.Says {
		if !bytes.Contains(last, []byte(text)) {
			r.t.Errorf("step %d: its last request does not say %q: %s", n, text, last)
		}
	}
}

func (r *prefixRig) sentAgainWithoutThinking(bodies [][]byte, guidance bool) {
	r.t.Helper()
	if len(bodies) != 2 {
		r.t.Fatalf("%d requests, want the refused one and one more", len(bodies))
	}
	if bytes.Contains(bodies[1], []byte(`"signature"`)) {
		r.t.Errorf("thinking was sent again: %s", bodies[1])
	}
	var said [2]string
	for i, raw := range bodies {
		var req prefixRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			r.t.Fatal(err)
		}
		for _, m := range req.Messages {
			withoutCacheMarks(m)
			content, _ := m["content"].([]any)
			m["content"] = slices.DeleteFunc(content, func(b any) bool {
				text, _ := b.(map[string]any)["text"].(string)
				return isThinking(b) || !guidance && strings.Contains(text, "hands-free-reply")
			})
		}
		all, _ := json.MarshalIndent([]any{withoutCacheMarks(req.System), withoutCacheMarks(req.Tools), req.Messages}, "", " ")
		said[i] = string(all)
	}
	if said[0] != said[1] && !r.act.Shrinks {
		r.t.Errorf("more than the thinking changed:\n%s\n%s", said[0], said[1])
	}
}

func eachPrefixAct(t *testing.T, run func(*testing.T, prefixAct, bool)) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "prefix_acts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var acts []prefixAct
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&acts); err != nil {
		t.Fatal(err)
	}
	for _, act := range acts {
		for _, route := range []string{"direct", "routed"} {
			if act.Only == "" || act.Only == route {
				t.Run(act.Name+"/"+route, func(t *testing.T) { run(t, act, route == "routed") })
			}
		}
	}
}

// Request N+1 of a figaro begins with request N, or the vendor refuses the
// thinking of answer N. Each row is something that happens to a figaro.
func TestWhatEachActDoesToTheThinkingBeforeIt(t *testing.T) {
	eachPrefixAct(t, func(t *testing.T, act prefixAct, routed bool) { newPrefixRig(t, act, routed).run() })
}
