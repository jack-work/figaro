package anthropic

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jack-work/figaro/internal/provider"
)

func TestAPIErrorMessage(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "typed message",
			status: 404,
			body:   `{"type":"error","error":{"type":"not_found_error","message":"model: claude-bogus-9"}}`,
			want:   "not_found_error: model: claude-bogus-9 (404)",
		},
		{
			name:   "message without type",
			status: 400,
			body:   `{"error":{"message":"bad thing"}}`,
			want:   "bad thing (400)",
		},
		{
			name:   "non-json body",
			status: 502,
			body:   "upstream boom",
			want:   "HTTP 502: upstream boom",
		},
		{
			name:   "empty body",
			status: 500,
			body:   "",
			want:   "HTTP 500",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := apiErrorMessage(tc.status, []byte(tc.body)); got != tc.want {
				t.Errorf("apiErrorMessage(%d, %q) = %q, want %q", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

// Only the vendor's sentences, in its own error type and status, say that it
// cannot verify thinking: a prefix changed, or another vendor sealed it.
func TestWhichRefusalIsAboutTheThinking(t *testing.T) {
	const words = "messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation."
	refusal := func(kind, message string) string {
		body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
		return string(body)
	}
	whole := refusal("invalid_request_error", words)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"the vendor's words", 400, whole, true},
		{"and what changed", 400, refusal("invalid_request_error", words+" The system prompt differs."), true},
		{"a signature that does not verify", 400, refusal("invalid_request_error", "messages.1.content.0: Invalid `signature` in `thinking` block"), true},
		{"a sealed block that does not verify", 400, refusal("invalid_request_error", "messages.23.content.2: Invalid `data` in `redacted_thinking` block"), true},
		{"thinking that was modified", 400, refusal("invalid_request_error", "messages.1.content.0: `thinking` blocks in the latest assistant message cannot be modified"), false},
		{"another error type", 400, refusal("api_error", words), false},
		{"another status", 500, whole, false},
		{"a body that is cut", 400, whole[:len(whole)-3], false},
		{"a gateway's own error around it", 400, refusal("upstream_error", whole), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Anthropic{CacheNamespace: "messages"}).refusalOf(tc.status, []byte(tc.body), errors.New("as it came"))
			var refused *provider.ThinkingRefused
			if got := errors.As(err, &refused); got != tc.want {
				t.Errorf("%#v, want a refusal of the thinking: %v", err, tc.want)
			}
		})
	}
}
