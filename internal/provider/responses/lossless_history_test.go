package responses

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCacheMarkersPreserveOpaqueOutputAcrossToolRoundtrip(t *testing.T) {
	outputs := []json.RawMessage{
		json.RawMessage(`{ "type":"reasoning", "id":"rs_1", "encrypted_content":"opaque+/==", "summary":[], "future":{"version":17} }`),
		json.RawMessage(`{ "type":"message", "id":"msg_1", "role":"assistant", "status":"completed", "future":"keep", "content":[{"type":"output_text","text":"checking","annotations":[{"type":"future","value":3}],"future":true}] }`),
		json.RawMessage(`{ "type":"function_call", "id":"fc_1", "call_id":"call_1", "name":"lookup", "arguments":"{}", "future":[1,2] }`),
	}
	input := append([]json.RawMessage{userItem(t, "check")}, outputs...)
	input = append(input, json.RawMessage(`{"type":"function_call_output","call_id":"call_1","output":"found"}`))
	before := append([]json.RawMessage(nil), input...)
	marked, count := markPromptCacheBreakpoint(input)
	require.Equal(t, 1, count)
	for i, output := range outputs {
		restored := bytes.Replace(marked[i+1], []byte(`,"prompt_cache_breakpoint":{"type":"explicit"}`), nil, 1)
		assert.Equal(t, string(output), string(restored), "output item %d may differ only by the intended marker insertion", i)
	}
	assert.Equal(t, before, input, "the retained projection must not change")
	assert.Equal(t, []int{2}, breakpointsIn(t, marked), "the legacy assistant boundary stays unchanged")
}
