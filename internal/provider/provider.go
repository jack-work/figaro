package provider

import (
	"context"
	"encoding/json"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/arialog"
)

type ModelInfo struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	models.Entry
}

func Pickable(all []ModelInfo) []ModelInfo {
	out := make([]ModelInfo, 0, len(all))
	for _, m := range all {
		if !m.Hidden {
			out = append(out, m)
		}
	}
	return out
}

type Tool struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Parameters  interface{} `json:"parameters"`
}

type Knobs struct {
	Model            string
	MaxTokens        int
	ReminderRenderer string
	Lease            string
	Sandbox          string
}

type Bus interface {
	PushDelta(content message.Content)
	PushFigaro(msg message.Message, cache ...AssistantCache)
	PushToolInvokeStart(toolCallID, toolName string)
	PushToolInvokeDelta(toolCallID, partialJSON string)
	PushToolReady(call message.Content)
	PushMessageEnd(stopReason string)
}

type AssistantCache struct {
	Namespace   string
	Payload     []json.RawMessage
	Fingerprint string
}

type Form interface {
	PatchesBetween(after, upTo uint64) ([]message.Patch, error)
}

type EntryEncoder interface {
	TranslatorChannel() string
	EncodeMessage(msg message.Message, prev form.Snapshot) ([]json.RawMessage, error)
	Fingerprint() string
}

type SendInput struct {
	CheckContext func(int) error
	AriaID       string
	FigLog       arialog.Log[message.Message]
	Snapshot     form.Snapshot
	Form         Form
	Studies      map[string]Form
	Tools        []Tool
	MaxTokens    int
	RowsMemory   *RowsMemory

	EffortInModel bool

	TextOnly string
	Images   ImageLimits
}

type ImageLimits struct {
	MaxBytes int
	BytesWhy string
	MaxCount int
	CountWhy string
}

type Provider interface {
	Name() string

	Fingerprint() string

	Models(ctx context.Context) ([]ModelInfo, error)
	SetModel(model string)

	Send(ctx context.Context, in SendInput, bus Bus) error
}

type ModelSeeder interface {
	SeedModel(model string) (models.Entry, bool)
}

type CatalogStatus interface {
	CatalogOff() bool
}

const StreamRequestBodyKey = "system.stream_request_body"

func StreamsRequestBody(snapshot form.Snapshot) bool {
	raw, ok := snapshot.Get(StreamRequestBodyKey)
	if !ok {
		return true
	}
	var on bool
	if json.Unmarshal(raw, &on) != nil {
		return true
	}
	return on
}
