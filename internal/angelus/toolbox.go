package angelus

import (
	"context"
	"fmt"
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

func (h *handlers) leaveBox(ariaID, box string) func() error {
	return func() error {
		loaded, _ := h.settings()
		if _, boxed := loaded.Box(box); !boxed {
			if h.angelus.Sessions != nil {
				h.angelus.Sessions.KillScope(ariaID)
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := sandbox.KillBoxScope(ctx, loaded, box, ariaID)
		return err
	}
}

func (h *handlers) rebindToolbox(ariaID string, cb *form.State) figaro.ToolboxFactory {
	open := h.toolboxFor(ariaID, cb)
	return func(ctx context.Context, box string) (figaro.Toolbox, error) {
		loaded, _ := h.settings()
		if _, boxed := loaded.Box(box); boxed && cb.Snapshot().Lookup("system.cwd") != nil {
			drop := form.Build(form.Snapshot{}, nil, []string{"system.cwd"})
			if _, err := h.angelus.Backend.ApplyFormPrivileged(ariaID, drop); err != nil {
				return figaro.Toolbox{}, fmt.Errorf("drop the cwd it had outside box %s: %w", box, err)
			}
			cb.Apply(drop)
		}
		return open(ctx, box)
	}
}
