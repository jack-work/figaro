package tool

import (
	"context"

	"github.com/jack-work/figaro/api/message"
)

type OnOutput func(chunk []byte)

type Tool interface {
	Name() string
	Description() string
	Parameters() any

	Execute(ctx context.Context, args map[string]any, onOutput OnOutput) ([]message.Content, error)
}
