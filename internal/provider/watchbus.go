package provider

import (
	"sync/atomic"

	"github.com/jack-work/figaro/api/message"
)

type WatchBus struct {
	Bus
	spoke atomic.Bool
}

func (b *WatchBus) Spoke() bool { return b.spoke.Load() }

func (b *WatchBus) PushDelta(content message.Content) {
	b.spoke.Store(true)
	b.Bus.PushDelta(content)
}

func (b *WatchBus) PushFigaro(msg message.Message, cache ...AssistantCache) {
	b.spoke.Store(true)
	b.Bus.PushFigaro(msg, cache...)
}

func (b *WatchBus) PushToolInvokeStart(toolCallID, toolName string) {
	b.spoke.Store(true)
	b.Bus.PushToolInvokeStart(toolCallID, toolName)
}

func (b *WatchBus) PushToolInvokeDelta(toolCallID, partialJSON string) {
	b.spoke.Store(true)
	b.Bus.PushToolInvokeDelta(toolCallID, partialJSON)
}

func (b *WatchBus) PushToolReady(call message.Content) {
	b.spoke.Store(true)
	b.Bus.PushToolReady(call)
}

func (b *WatchBus) PushMessageEnd(stopReason string) {
	b.spoke.Store(true)
	b.Bus.PushMessageEnd(stopReason)
}
