package angelus

import (
	"context"
	"log/slog"
	"time"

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
		return figaro.Toolbox{Box: box, Tools: reg, Leave: h.leaveBox(ariaID, box), Close: func() { opened.Close() }}, nil
	}
}

func (h *handlers) leaveBox(ariaID, box string) func() {
	return func() {
		loaded, _ := h.settings()
		if _, boxed := loaded.Box(box); !boxed {
			if h.angelus.Sessions != nil {
				h.angelus.Sessions.KillScope(ariaID)
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := sandbox.KillBoxScope(ctx, loaded, box, ariaID); err != nil {
			slog.Warn("sessions in the box the aria left may outlive the move", "id", ariaID, "box", box, "err", err)
		}
	}
}
