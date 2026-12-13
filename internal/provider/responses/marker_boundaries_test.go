package responses

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLosslessMarkerBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		input    []string
		boundary []int
		invalid  bool
	}{
		{name: "ordered opaque tool history", input: []string{
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"check"}]}`,
			`{ "type":"reasoning", "id":"rs_1", "encrypted_content":"opaque+/==", "summary":[], "future":{"version":17} }`,
			`{ "type":"message", "id":"msg_1", "role":"assistant", "status":"completed", "future":"keep", "content":[{"type":"output_text","text":"checking","annotations":[{"type":"future","value":3}],"future":true}] }`,
			`{ "type":"function_call", "id":"fc_1", "call_id":"call_1", "name":"lookup", "arguments":"{}", "future":[1,2] }`,
			`{"type":"function_call_output","call_id":"call_1","output":"found"}`,
		}, boundary: []int{2}},
		{name: "duplicate exact content with stale typed leaf", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old"}],"content":[{}]}`}},
		{name: "duplicate exact content with null leaf", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old"}],"content":[null]}`}},
		{name: "sole folded content", input: []string{`{"type":"message","role":"assistant","Content":[{"type":"output_text","text":"ok"}]}`}, boundary: []int{0}},
		{name: "folded content replaces empty object", input: []string{`{"type":"message","role":"assistant","content":[{}],"CONTENT":[{"type":"output_text","text":"ok"}]}`}, boundary: []int{0}},
		{name: "folded content replaces null", input: []string{`{"type":"message","role":"assistant","content":[null],"Content":[{"type":"output_text","text":"ok"}]}`}, boundary: []int{0}},
		{name: "exact content replaces folded", input: []string{`{"type":"message","role":"assistant","CONTENT":[{}],"content":[{"type":"output_text","text":"ok"}]}`}, boundary: []int{0}},
		{name: "folded null replaces content", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}],"Content":null}`}},
		{name: "folded empty object replaces content", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}],"Content":[{}]}`}},
		{name: "folded marker", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","Prompt_Cache_Breakpoint":null}]}`}},
		{name: "empty content object", input: []string{`{"type":"message","role":"assistant","content":[{}]}`}},
		{name: "null marker", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","prompt_cache_breakpoint":null}]}`}},
		{name: "malformed JSON", input: []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"broken"}`}, invalid: true},
		{name: "first user", input: []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`}},
		{name: "tool result", input: []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`, `{ "type":"function_call","call_id":"c","name":"lookup","arguments":"{}","future":true }`, `{"type":"function_call_output","call_id":"c","output":"ok"}`}},
		{name: "unknown assistant fields", input: []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`, `{ "type":"message","role":"assistant","id":"m","future":true,"content":[{"type":"output_text","text":"ok","annotations":[],"future":true}] }`}, boundary: []int{1}},
		{name: "encrypted reasoning", input: []string{`{"type":"message","role":"developer","content":[{"type":"input_text","text":"stable"}]}`, `{ "type":"reasoning","encrypted_content":"opaque","summary":[],"future":true }`}},
		{name: "multimodal input", input: []string{`{"type":"message","role":"user","future":"keep","content":[{"type":"input_text","text":"look","future":7},{"type":"input_image","image_url":"data:image/png;base64,AA==","detail":"original","future":true}]}`, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`}, boundary: []int{1}},
		{name: "existing marker", input: []string{`{ "type":"message","role":"assistant","content":[{"type":"output_text","text":"first","prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}}] }`}, boundary: []int{0}},
		{name: "multiple blocks with escaped braces", input: []string{` {"type":"message","role":"assistant","content" : [ {"type":"output_text","text":"brace } and quote \"", "future":{"content":[1]}} , {"type":"output_text","text":"last" } ],"future":12} `}, boundary: []int{0}},
		{name: "escaped content key", input: []string{`{"type":"message","role":"assistant","cont\u0065nt":[{"type":"output_text","text":"ok"}],"future":null}`}, boundary: []int{0}},
	}
	marker := []byte(`,"prompt_cache_breakpoint":{"type":"explicit"}`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := make([]json.RawMessage, len(tc.input))
			for i, raw := range tc.input {
				input[i] = json.RawMessage(raw)
			}
			marked, count := markPromptCacheBreakpoint(input)
			assert.Equal(t, len(tc.boundary), count)
			assert.Equal(t, tc.boundary, breakpointsIn(t, marked))
			for i := range input {
				require.Equal(t, !tc.invalid, json.Valid(marked[i]))
				restored := bytes.Replace(marked[i], marker, nil, 1)
				assert.Equal(t, tc.input[i], string(restored), "all original bytes must survive the one allowed insertion")
				assert.Equal(t, tc.input[i], string(input[i]), "retained projection must remain unchanged")
			}
			twice, _ := markPromptCacheBreakpoint(marked)
			assert.Equal(t, marked, twice, "existing markers and their options remain byte-identical")
		})
	}
}
