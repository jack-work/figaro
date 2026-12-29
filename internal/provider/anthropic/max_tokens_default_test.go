package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/provider"
)

func TestAModelThatThinksGetsRoomToAnswerWhenNobodyChoseALimit(t *testing.T) {
	limit := func(a *Anthropic, model string, set map[string]json.RawMessage, asked int) int {
		req, _, err := a.projectRequest(provider.PerMessageRows(nil, nil), form.FromMap(set), nil, asked, false, model)
		if err != nil {
			t.Fatal(err)
		}
		return req.MaxTokens
	}
	thinks := map[string]json.RawMessage{"system.thinking_effort": json.RawMessage(`"high"`)}
	bare, chose := &Anthropic{}, &Anthropic{MaxTokens: 5000}
	for _, c := range []struct {
		what string
		got  int
		want int
	}{
		{"thinks, nobody chose", limit(bare, "claude-opus-5-5", thinks, 0), 32000},
		{"does not think", limit(bare, "claude-opus-5-5", nil, 0), 8192},
		{"the form chose", limit(bare, "claude-opus-5-5", thinks, 9000), 9000},
		{"the provider file chose", limit(chose, "claude-opus-5-5", thinks, 0), 5000},
	} {
		if c.got != c.want {
			t.Errorf("%s: max_tokens %d, want %d", c.what, c.got, c.want)
		}
	}
}
