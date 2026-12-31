package angelus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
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
	if config.SandboxNamed(box) == config.LocalSandbox {
		if err := h.angelus.learnLocalTools(ctx, loaded); err != nil {
			return figaro.Toolbox{}, err
		}
	}
	opened, err := sandbox.Open(ctx, h.angelus.Sessions, loaded, box, ariaID, cwd)
	if err != nil {
		return figaro.Toolbox{}, err
	}
	reg := h.toolsIn(box, ariaID, func() *tool.Registry {
		return tool.DefaultRegistry(opened, cwdFromForm(cb, opened), tool.WithImageBudget(loaded.InlineImageBudget()))
	})
	return figaro.Toolbox{Box: box, Tools: reg, Check: h.boxStillServed(box), Close: func() { opened.Close() }}, nil
}

func (a *Angelus) learnLocalTools(ctx context.Context, loaded *config.Loaded) error {
	b, boxed := loaded.LocalBox()
	if !boxed || a.ToolCgroups == nil {
		return nil
	}
	cgroups, err := sandbox.ToolCgroups(ctx, b, config.LocalSandbox)
	if err != nil {
		return err
	}
	if cgroups == "" {
		return errors.New("box local runs its tools in no cgroup of their own, so what they ask of this daemon would pass for its owner's word: set Delegate=yes on the unit of figaro box serve; [authz] peer_check = false runs them unattributed")
	}
	return a.ToolCgroups.Under(cgroups)
}

const learnTimeout = 10 * time.Second

func (a *Angelus) LearnLocalTools(ctx context.Context, loaded *config.Loaded) {
	ctx, cancel := context.WithTimeout(ctx, learnTimeout)
	defer cancel()
	if err := a.learnLocalTools(ctx, loaded); err != nil {
		slog.Error("the tools of box local are not known yet: a figaro learns them when it opens there", "err", err)
	}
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
		if !loaded.KeepsItsOwnPaths(box) || cb.Snapshot().Lookup("system.cwd") == nil {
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

func (h *handlers) forgetForeignBound(ariaID string, cb *form.State, loaded *config.Loaded) {
	bound := cb.Snapshot().Lookup(form.SandboxBoundKey)
	if bound == nil || *bound == "local" {
		return
	}
	if _, here := loaded.Box(*bound); here {
		return
	}
	drop := form.Build(form.Snapshot{}, nil, []string{form.SandboxBoundKey})
	if _, err := h.angelus.Backend.ApplyFormPrivileged(ariaID, drop); err != nil {
		slog.Warn("could not forget a bound box this node does not have", "aria", ariaID, "box", *bound, "err", err)
		return
	}
	cb.Apply(drop)
	slog.Info("the box this aria's tools were last bound to is not configured on this node, so its sessions there were the other node's to end; forgotten", "aria", ariaID, "box", *bound)
}
