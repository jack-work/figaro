package figaro

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/tool"
)

const sandboxKey = "system.sandbox"

type Toolbox struct {
	Box   string
	Tools *tool.Registry
	Leave func()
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

func (t *Toolbox) leave() {
	if t != nil && t.Leave != nil {
		t.Leave()
	}
}

func (a *Agent) toolboxMoved() (bool, string) {
	if a.toolboxIn == nil {
		return false, ""
	}
	cur := a.toolbox.Load()
	want := SandboxOf(a.Snapshot())
	return cur != nil && cur.Box != want, want
}

func (a *Agent) syncToolbox(ctx context.Context) error {
	if a.toolboxIn == nil {
		return nil
	}
	want := SandboxOf(a.Snapshot())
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
	cur.leave()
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
