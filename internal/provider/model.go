package provider

import (
	"regexp"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

var budgetedClaude = regexp.MustCompile(`claude-(?:` +
	`[123](?:[-.]|$)|instant|` +
	`4(?:[-.][0-5])?-(?:opus|sonnet|haiku))|` +
	`(?:opus|sonnet|haiku)-4(?:[-.][0-5])?(?:$|[-@:]\d{6}|[-@:]?[a-z])`)

var versionedClaude = regexp.MustCompile(`(?:opus|sonnet|haiku|fable|mythos)-\d`)

func NamesItsClaudeVersion(model string) bool {
	return versionedClaude.MatchString(strings.ToLower(model))
}

func WantsThinkingBudget(model string) bool {
	name := strings.ToLower(model)
	hidesWhoAnswers := strings.HasSuffix(name, "@auto") && !NamesItsClaudeVersion(name)
	return hidesWhoAnswers || budgetedClaude.MatchString(name)
}

var claudeNames = regexp.MustCompile(`claude|anthropic|opus|sonnet|haiku|fable|mythos`)

func MayBeClaude(model string) bool {
	name := strings.ToLower(model)
	return name == "" || strings.HasSuffix(name, "@auto") || claudeNames.MatchString(name)
}

var messageEffortFragments = []string{
	"opus-5",
	"sonnet-5-5", "sonnet-5.5",
	"haiku-5-5", "haiku-5.5",
	"fable-5-1", "fable-5.1",
	"mythos-5-1", "mythos-5.1",
}

func SupportsMessageEffort(model string) bool {
	for _, frag := range messageEffortFragments {
		if strings.Contains(model, frag) {
			return true
		}
	}
	return false
}

func DefaultMessageEffort(model string) string {
	if strings.Contains(model, "sonnet-5-6") {
		return "medium"
	}
	return "high"
}

const ThinkingEffortKey = "system.thinking_effort"

type CacheKeeper interface {
	KeepsCacheOnChange(key string, snap form.Snapshot) bool
}
