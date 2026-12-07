package provider

import (
	"strings"

	"github.com/jack-work/figaro/api/form"
)

var adaptiveThinkingFragments = []string{
	"opus-4-6", "opus-4.6", "opus-4-7", "opus-4.7", "opus-4-8", "opus-4.8",
	"sonnet-4-6", "sonnet-4.6",
	"opus-5", "sonnet-5", "fable-5", "mythos-5", "haiku-5",
}

func IsAdaptiveThinkingModel(model string) bool {
	for _, frag := range adaptiveThinkingFragments {
		if strings.Contains(model, frag) {
			return true
		}
	}
	return false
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

const ThinkingEffortKey = "system.thinking_effort"

type CacheKeeper interface {
	KeepsCacheOnChange(key string, snap form.Snapshot) bool
}
