package provider

import "testing"

// Only Claude up to 4.5 takes a thinking budget. The list is closed: a name it
// does not know, of any family, gets adaptive thinking.
func TestOnlyClaudeUpTo45WantsAThinkingBudget(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-4-5-20251101":                    true,
		"claude-opus-4-5":                             true,
		"claude-opus-4.5":                             true,
		"claude-opus-4-1-20250805":                    true,
		"claude-opus-4-20250514":                      true,
		"claude-sonnet-4":                             true,
		"claude-sonnet-4@20250514":                    true,
		"claude-sonnet-4-5-20250929":                  true,
		"claude-sonnet-4.5:thinking":                  true,
		"claude-haiku-4-5-20251001":                   true,
		"claude-haiku-4-5-latest":                     true,
		"claude-4.5-sonnet":                           true,
		"claude-4-opus":                               true,
		"claude-3-7-sonnet-20250219":                  true,
		"claude-3.5-haiku":                            true,
		"claude-3-opus-20240229":                      true,
		"anthropic/claude-sonnet-4.5":                 true,
		"us.anthropic.claude-haiku-4-5-20251001-v1:0": true,

		"claude-opus-4-6":           false,
		"claude-opus-4.6":           false,
		"claude-sonnet-4-6":         false,
		"claude-sonnet-4.6":         false,
		"claude-opus-4-7":           false,
		"claude-opus-4-8":           false,
		"claude-opus-4.8":           false,
		"claude-4.6-opus":           false,
		"claude-opus-5":             false,
		"claude-opus-5-20260601":    false,
		"claude-opus-5-5":           false,
		"claude-opus-5.5":           false,
		"claude-sonnet-5":           false,
		"claude-haiku-5-5":          false,
		"claude-fable-5":            false,
		"claude-mythos-5":           false,
		"claude-opus-10":            false,
		"gemini-4-neon":             false,
		"explabs/gemini-4-neon":     false,
		"gemini/gemini-3-flash":     false,
		"a-model-nobody-heard-of-4": false,
	} {
		if got := WantsThinkingBudget(model); got != want {
			t.Errorf("WantsThinkingBudget(%q) = %v, want %v", model, got, want)
		}
	}
}

// A name that does not say who answers may be Claude, which refuses thinking
// that came back without its signature.
func TestANameThatHidesTheVendorMayBeClaude(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-5":           true,
		"gemini/claude-opus-5-5":  true,
		"us.anthropic.some-model": true,
		"Sonnet-5":                true,
		"best@auto":               true,
		"":                        true,
		"gemini-4-neon":           false,
		"explabs/gemini-4-neon":   false,
		"glm-5":                   false,
		"deepseek-v4-pro":         false,
	} {
		if got := MayBeClaude(model); got != want {
			t.Errorf("MayBeClaude(%q) = %v, want %v", model, got, want)
		}
	}
}
