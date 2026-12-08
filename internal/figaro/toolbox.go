package figaro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/tool"
)

const sandboxKey = "system.sandbox"

const reapTimeout = 10 * time.Second

type Toolbox struct {
	Box   string
	Tools *tool.Registry
	Check func() error
	Close func()
}

func SandboxOf(snap form.Snapshot) string {
	if s := snapshotString(snap, sandboxKey); s != "" {
		return s
	}
	return "local"
}

type ToolboxFactory func(ctx context.Context, box string) (Toolbox, error)

type BoxReaper func(ctx context.Context, box string) (contained bool, err error)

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
		if cur.Check != nil {
			if err := cur.Check(); err != nil {
				return fmt.Errorf("sandbox %q: %w", want, err)
			}
		}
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

const unconfirmedLead = "the sessions of scope "

func UnconfirmedMarker(box, scope string, at time.Time) string {
	return fmt.Sprintf(unconfirmedLead+"%s in box %s were ended at %s, but the box did not confirm it ended what they started that outlived them (background jobs, setsid children), so some may still run there", scope, box, at.UTC().Format(time.RFC3339))
}

func Unconfirmed(marker json.RawMessage) bool {
	var s string
	return json.Unmarshal(marker, &s) == nil && strings.HasPrefix(s, unconfirmedLead)
}

type reapOutcome struct {
	box       string
	marked    json.RawMessage
	contained bool
	err       error
}

func (a *Agent) reapLeft() {
	if a.reapIn == nil || a.form == nil {
		return
	}
	if len(form.UnreapedBoxes(a.form.Snapshot())) == 0 || !a.reaping.CompareAndSwap(false, true) {
		return
	}
	a.reaps.Add(1)
	go func() {
		defer a.reaps.Done()
		defer a.reaping.Store(false)
		snap := a.form.Snapshot()
		var out []reapOutcome
		for _, box := range form.UnreapedBoxes(snap) {
			marked, _ := snap.Get(form.SandboxUnreapedOf(box))
			if cur := a.toolbox.Load(); (cur != nil && cur.Box == box) || Unconfirmed(marked) {
				continue
			}
			out = append(out, reapOutcome{box: box, marked: marked})
		}
		var wg sync.WaitGroup
		for i := range out {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(a.life, reapTimeout)
				defer cancel()
				out[i].contained, out[i].err = a.reapIn(ctx, out[i].box)
			}()
		}
		wg.Wait()
		for _, o := range out {
			a.settleReap(o)
		}
	}()
}

func (a *Agent) settleReap(o reapOutcome) {
	said := "ended"
	switch {
	case o.err != nil:
		said = o.err.Error()
	case !o.contained:
		said = "uncontained"
	}
	if a.reapSaid[o.box] != said {
		a.reapSaid[o.box] = said
		switch said {
		case "ended":
		case "uncontained":
			slog.Warn("ended the sessions in a box the aria left, but the box has no cgroup: processes that left their group may still run there", "aria", a.id, "box", o.box)
		default:
			slog.Warn("sessions left in a box the aria moved out of are not ended yet", "aria", a.id, "box", o.box, "err", o.err)
		}
	}
	if o.err != nil || a.life.Err() != nil || a.backend == nil {
		return
	}
	snap := a.form.Snapshot()
	key := form.SandboxUnreapedOf(o.box)
	if now, ok := snap.Get(key); !ok || !bytes.Equal(now, o.marked) {
		return
	}
	var patch form.Patch
	if o.contained {
		patch = form.Build(snap, nil, []string{key})
	} else {
		final, _ := json.Marshal(UnconfirmedMarker(o.box, a.id, time.Now()))
		patch = form.Build(snap, map[string]json.RawMessage{key: final}, nil)
	}
	if _, err := a.backend.ApplyFormPrivileged(a.id, patch); err != nil {
		slog.Error("record the end of a box's sessions", "aria", a.id, "box", o.box, "err", err)
		return
	}
	a.form.Apply(patch)
}
