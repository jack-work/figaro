package angelus

import (
	"context"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/sandbox"
	"github.com/jack-work/figaro/internal/tool"
)

func (h *handlers) toolboxFor(ariaID string, cb *form.State) figaro.ToolboxFactory {
	return func(ctx context.Context, box string) (figaro.Toolbox, error) {
		loaded, _ := h.settings()
		cwd := ""
		if s := cb.Snapshot().Lookup("system.cwd"); s != nil {
			cwd = *s
		}
		opened, err := sandbox.Open(ctx, h.angelus.Sessions, loaded, box, ariaID, cwd)
		if err != nil {
			return figaro.Toolbox{}, err
		}
		reg := h.toolsIn(box, ariaID, func() *tool.Registry {
			return tool.DefaultRegistry(opened, cwdFromForm(cb, opened), tool.WithImageBudget(loaded.InlineImageBudget()))
		})
		return figaro.Toolbox{Box: box, Tools: reg, Close: func() { opened.Close() }}, nil
	}
}
