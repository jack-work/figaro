package angelus

import (
	"context"
	"fmt"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/sandbox"
	"github.com/jack-work/figaro/internal/tool"
)

func (h *handlers) toolboxFor(ariaID string, cb *form.State) figaro.ToolboxFactory {
	return func(ctx context.Context, box string) (figaro.Toolbox, error) {
		cwd := ""
		if s := cb.Snapshot().Lookup("system.cwd"); s != nil {
			cwd = *s
		}
		return h.openToolbox(ctx, ariaID, cb, box, cwd)
	}
}

func (h *handlers) openToolbox(ctx context.Context, ariaID string, cb *form.State, box, cwd string) (figaro.Toolbox, error) {
	loaded, _ := h.settings()
	opened, err := sandbox.Open(ctx, h.angelus.Sessions, loaded, box, ariaID, cwd)
	if err != nil {
		return figaro.Toolbox{}, err
	}
	reg := h.toolsIn(box, ariaID, func() *tool.Registry {
		return tool.DefaultRegistry(opened, cwdFromForm(cb, opened), tool.WithImageBudget(loaded.InlineImageBudget()))
	})
	return figaro.Toolbox{Box: box, Tools: reg, Close: func() { opened.Close() }}, nil
}

func (h *handlers) reapIn(ariaID string) figaro.BoxReaper {
	return func(ctx context.Context, box string) error {
		_, err := h.reapBox(ctx, ariaID, box)
		return err
	}
}

func (h *handlers) reapBox(ctx context.Context, ariaID, box string) (int, error) {
	loaded, _ := h.settings()
	if _, boxed := loaded.Box(box); !boxed {
		if h.angelus.Sessions == nil {
			return 0, nil
		}
		return h.angelus.Sessions.KillScope(ariaID), nil
	}
	return sandbox.KillBoxScope(ctx, loaded, box, ariaID)
}

func (h *handlers) rebindToolbox(ariaID string, cb *form.State) figaro.ToolboxFactory {
	open := h.toolboxFor(ariaID, cb)
	return func(ctx context.Context, box string) (figaro.Toolbox, error) {
		loaded, _ := h.settings()
		if _, boxed := loaded.Box(box); !boxed || cb.Snapshot().Lookup("system.cwd") == nil {
			return open(ctx, box)
		}
		opened, err := h.openToolbox(ctx, ariaID, cb, box, "")
		if err != nil {
			return figaro.Toolbox{}, err
		}
		drop := form.Build(form.Snapshot{}, nil, []string{"system.cwd"})
		if _, err := h.angelus.Backend.ApplyFormPrivileged(ariaID, drop); err != nil {
			opened.Close()
			return figaro.Toolbox{}, fmt.Errorf("drop the cwd it had outside box %s: %w", box, err)
		}
		cb.Apply(drop)
		return opened, nil
	}
}
