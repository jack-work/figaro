package figaro

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/tool"
)

const sandboxKey = "system.sandbox"

type Toolbox struct {
	Box   string
	Tools *tool.Registry
	Leave func() error
	Close func()
}

func SandboxOf(snap form.Snapshot) string {
	if s := snapshotString(snap, sandboxKey); s != "" {
		return s
	}
	return "local"
}

type ToolboxFactory func(ctx context.Context, box string) (Toolbox, error)

func (t *Toolbox) close() {
	if t != nil && t.Close != nil {
		t.Close()
	}
}

func (a *Agent) tools() *tool.Registry {
	if t := a.toolbox.Load(); t != nil {
		return t.Tools
	}
	return nil
}

func (t *Toolbox) leave() error {
	if t == nil || t.Leave == nil {
		return nil
	}
	return t.Leave()
}

func (a *Agent) toolboxMoved() (bool, string) {
	if a.toolboxIn == nil {
		return false, ""
	}
	cur := a.toolbox.Load()
	want := SandboxOf(a.Snapshot())
	return cur != nil && cur.Box != want, want
}

func (a *Agent) syncToolbox(ctx context.Context, snap form.Snapshot) error {
	if a.toolboxIn == nil {
		return nil
	}
	want := SandboxOf(snap)
	cur := a.toolbox.Load()
	if cur != nil && cur.Box == want {
		return nil
	}
	next, err := a.toolboxIn(ctx, want)
	if err != nil {
		return fmt.Errorf("sandbox %q: %w", want, err)
	}
	next.Box = want
	a.toolbox.Store(&next)
	if err := cur.leave(); err != nil {
		a.warnUnreaped(cur.Box, err)
	}
	cur.close()
	from := ""
	if cur != nil {
		from = cur.Box
	}
	slog.Info("tools rebound", "aria", a.id, "from", from, "to", want)
	return nil
}

func (a *Agent) bindToolbox(box Toolbox, static *tool.Registry) {
	if box.Tools == nil {
		box.Tools = static
	}
	if box.Tools == nil && box.Close == nil {
		return
	}
	if box.Box == "" {
		box.Box = "local"
	}
	a.toolbox.Store(&box)
}

func (a *Agent) warnUnreaped(box string, err error) {
	why := fmt.Sprintf("moved out of box %s, but its sessions there (scope %s) could not be ended and may still run: %v", box, a.id, err)
	slog.Warn("sessions left in a box after a move", "aria", a.id, "box", box, "err", err)
	if a.form == nil || a.backend == nil {
		return
	}
	raw, _ := json.Marshal(why)
	patch := form.RuntimeSet(a.form.Snapshot(), map[string]json.RawMessage{form.SandboxUnreapedKey: raw})
	if _, err := a.backend.ApplyFormPrivileged(a.id, patch); err != nil {
		slog.Error("record unreaped sessions", "aria", a.id, "err", err)
		return
	}
	a.form.Apply(patch)
}
