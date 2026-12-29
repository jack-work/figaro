package provider

import (
	"fmt"

	"github.com/jack-work/figaro/api/message"
)

func AnthropicStopReason(raw string) message.StopReason {
	switch raw {
	case "end_turn", "stop", "stop_sequence":
		return message.StopEnd
	case "max_tokens", "length":
		return message.StopLength
	case "tool_use":
		return message.StopToolInvoke
	case string(message.StopAborted):
		return message.StopAborted
	}
	return message.StopError
}

type CompletionFault struct {
	Provider string
	Wire     string
	Empty    bool
	Category string
}

func (f *CompletionFault) Error() string {
	switch {
	case f.Wire == "":
		return f.Provider + ": the stream closed with no stop reason"
	case f.Wire == "refusal" || f.Wire == "content_filter":
		why := "stop_reason=" + f.Wire
		if f.Category != "" {
			why += ", category=" + f.Category
		}
		return fmt.Sprintf("%s: the provider refused the completion (%s): the conversation likely contains content the upstream filter rejected", f.Provider, why)
	case f.Empty:
		return fmt.Sprintf("%s: the provider returned an empty completion (stop_reason=%s)", f.Provider, f.Wire)
	}
	return fmt.Sprintf("%s: the provider stopped for a reason figaro does not know (stop_reason=%s)", f.Provider, f.Wire)
}

func (f *CompletionFault) CleanEmpty() bool {
	return f.Empty && AnthropicStopReason(f.Wire) == message.StopEnd
}

func CheckCompletion(providerName string, msg message.Message, wire string) error {
	empty := len(msg.Content) == 0
	if !empty && msg.StopReason != message.StopError {
		return nil
	}
	return &CompletionFault{Provider: providerName, Wire: wire, Empty: empty}
}
