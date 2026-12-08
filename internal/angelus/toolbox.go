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
	return figaro.Toolbox{Box: box, Tools: reg, Check: h.boxStillServed(box), Close: func() { opened.Close() }}, nil
}

func (h *handlers) boxStillServed(box string) func() error {
	return func() error {
		loaded, _ := h.settings()
		if _, boxed := loaded.Box(box); boxed {
			return nil
		}
		if box != "local" {
			return fmt.Errorf("box %s is no longer configured, so this aria's tools have nowhere to run; set system.sandbox to a box from [sandbox.boxes]", box)
		}
		if !loaded.LocalTools() {
			return sandbox.ErrLocalToolsOff
		}
		return nil
	}
}

func (h *handlers) reapIn(ariaID string) figaro.BoxReaper {
	return func(ctx context.Context, box string) (bool, error) {
		_, contained, err := h.reapBox(ctx, ariaID, box)
		return contained, err
	}
}

func (h *handlers) reapBox(ctx context.Context, ariaID, box string) (int, bool, error) {
	loaded, _ := h.settings()
	if _, boxed := loaded.Box(box); boxed {
		return sandbox.KillBoxScope(ctx, loaded, box, ariaID)
	}
	if box != "local" {
		return 0, false, fmt.Errorf("box %s is no longer configured", box)
	}
	if h.angelus.Sessions == nil {
		return 0, true, nil
	}
	n, contained := h.angelus.Sessions.KillScope(ariaID)
	return n, contained, nil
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
