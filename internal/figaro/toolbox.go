package figaro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/tool"
)

const sandboxKey = "system.sandbox"

const reapTimeout = 10 * time.Second

type Toolbox struct {
	Box   string
	Tools *tool.Registry
	Close func()
}

func SandboxOf(snap form.Snapshot) string {
	if s := snapshotString(snap, sandboxKey); s != "" {
		return s
	}
	return "local"
}

type ToolboxFactory func(ctx context.Context, box string) (Toolbox, error)

type BoxReaper func(ctx context.Context, box string) error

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
		a.reapLeft()
		return nil
	}
	next, err := a.toolboxIn(ctx, want)
	if err != nil {
		return fmt.Errorf("sandbox %q: %w", want, err)
	}
	next.Box = want
	from := ""
	if cur != nil {
		from = cur.Box
	}
	if err := a.leaving(from, want); err != nil {
		next.close()
		return fmt.Errorf("sandbox %q: record the move: %w", want, err)
	}
	a.toolbox.Store(&next)
	cur.close()
	slog.Info("tools rebound", "aria", a.id, "from", from, "to", want)
	a.reapLeft()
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
	if a.toolboxIn != nil && a.form != nil {
		if err := a.leaving(snapshotString(a.form.Snapshot(), form.SandboxBoundKey), box.Box); err != nil {
			slog.Error("record the box the tools are bound to", "aria", a.id, "box", box.Box, "err", err)
		}
	}
	a.toolbox.Store(&box)
	a.reapLeft()
}

func (a *Agent) leaving(from, to string) error {
	if a.form == nil || a.backend == nil {
		return nil
	}
	snap := a.form.Snapshot()
	set := map[string]json.RawMessage{}
	var drop []string
	if from != "" && from != to {
		set[form.SandboxUnreapedOf(from)], _ = json.Marshal(UnreapedMarker(from, a.id, time.Now()))
	}
	if snap.Has(form.SandboxUnreapedOf(to)) {
		drop = append(drop, form.SandboxUnreapedOf(to))
	}
	if snapshotString(snap, form.SandboxBoundKey) != to {
		set[form.SandboxBoundKey], _ = json.Marshal(to)
	}
	if len(set) == 0 && len(drop) == 0 {
		return nil
	}
	patch := form.Build(snap, set, drop)
	if _, err := a.backend.ApplyFormPrivileged(a.id, patch); err != nil {
		return err
	}
	a.form.Apply(patch)
	return nil
}

func UnreapedMarker(box, scope string, at time.Time) string {
	return fmt.Sprintf("sessions of scope %s may still run in box %s, which it left at %s", scope, box, at.UTC().Format(time.RFC3339))
}

func UnreapedBoxes(snap form.Snapshot) []string {
	var out []string
	prefix := form.SandboxUnreapedKey + "."
	for k := range snap.All() {
		if box, ok := strings.CutPrefix(k, prefix); ok && box != "" {
			out = append(out, box)
		}
	}
	return out
}

func (a *Agent) reapLeft() {
	if a.reapIn == nil || a.form == nil {
		return
	}
	snap := a.form.Snapshot()
	boxes := UnreapedBoxes(snap)
	if len(boxes) == 0 || !a.reaping.CompareAndSwap(false, true) {
		return
	}
	marked := make(map[string]json.RawMessage, len(boxes))
	for _, box := range boxes {
		marked[box], _ = snap.Get(form.SandboxUnreapedOf(box))
	}
	a.reaps.Add(1)
	go func() {
		defer a.reaps.Done()
		defer a.reaping.Store(false)
		for _, box := range boxes {
			if cur := a.toolbox.Load(); cur != nil && cur.Box == box {
				continue
			}
			ctx, cancel := context.WithTimeout(a.life, reapTimeout)
			err := a.reapIn(ctx, box)
			cancel()
			if err != nil {
				slog.Warn("sessions left in a box the aria moved out of are not ended yet", "aria", a.id, "box", box, "err", err)
				continue
			}
			a.reaped(box, marked[box])
		}
	}()
}

func (a *Agent) reaped(box string, marked json.RawMessage) {
	if a.life.Err() != nil || a.backend == nil {
		return
	}
	snap := a.form.Snapshot()
	key := form.SandboxUnreapedOf(box)
	if now, ok := snap.Get(key); !ok || !bytes.Equal(now, marked) {
		return
	}
	patch := form.Build(snap, nil, []string{key})
	if _, err := a.backend.ApplyFormPrivileged(a.id, patch); err != nil {
		slog.Error("clear a reaped box", "aria", a.id, "box", box, "err", err)
		return
	}
	a.form.Apply(patch)
}
