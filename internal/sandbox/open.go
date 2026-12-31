package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	api "github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/sandbox/box"
	"github.com/jack-work/figaro/internal/sandbox/local"
)

var ErrLocalToolsOff = errors.New("this daemon runs no tools as itself ([sandbox] local_tools = false): set system.sandbox to a box from [sandbox.boxes]")

type Opened struct {
	api.Sandbox
	Workspace string
}

func Open(ctx context.Context, host *local.Host, loaded *config.Loaded, kind, aria, workspace string) (Opened, error) {
	if b, ok := loaded.Box(kind); ok {
		if b.Exec == "" {
			return Opened{Sandbox: socketless{box: kind}}, nil
		}
		return openBox(ctx, kind, b, aria, workspace)
	}
	switch kind {
	case "", "local":
		if !loaded.LocalTools() {
			return Opened{}, ErrLocalToolsOff
		}
	case "bwrap":
		if !loaded.LocalTools() {
			return Opened{}, fmt.Errorf("bwrap was removed; set system.sandbox to a box from [sandbox.boxes]")
		}
		return Opened{}, fmt.Errorf("bwrap was removed; set system.sandbox to local, or to a box from [sandbox.boxes]")
	default:
		return Opened{}, fmt.Errorf("sandbox: unknown provider %q", kind)
	}
	if info, err := os.Stat(workspace); err != nil || !info.IsDir() {
		if workspace != "" {
			slog.Error("system.cwd is not a usable directory, falling back to the daemon's", "cwd", workspace)
		}
		workspace, _ = os.Getwd()
	}
	box, err := local.Provider{Host: host}.Open(ctx, api.Spec{Figaro: aria, Workspace: workspace, Env: ariaEnv(aria)})
	if err != nil {
		return Opened{}, err
	}
	return Opened{Sandbox: box, Workspace: workspace}, nil
}

func openBox(ctx context.Context, name string, b config.BoxConfig, aria, workspace string) (Opened, error) {
	opened, err := box.Provider{Name: name, Socket: b.Exec}.Open(ctx, api.Spec{Figaro: aria, Workspace: workspace, Env: ariaEnv(aria)})
	if err != nil {
		return Opened{}, err
	}
	return Opened{Sandbox: opened, Workspace: opened.(*box.Box).Workspace()}, nil
}

func KillBoxScope(ctx context.Context, loaded *config.Loaded, kind, aria string) (int, bool, error) {
	b, ok := loaded.Box(kind)
	if !ok || b.Exec == "" {
		return 0, true, nil
	}
	return box.Provider{Name: kind, Socket: b.Exec}.KillScope(ctx, aria)
}

func Running(ctx context.Context, b config.BoxConfig, kind, aria string) (int, error) {
	return box.Provider{Name: kind, Socket: b.Exec}.Running(ctx, aria)
}

func ToolCgroups(ctx context.Context, b config.BoxConfig, kind string) (string, error) {
	return box.Provider{Name: kind, Socket: b.Exec}.ToolCgroups(ctx)
}

func ariaEnv(aria string) map[string]string {
	env := map[string]string{
		"FIGARO_NO_BIND":      "1",
		"GIT_EDITOR":          "true",
		"GIT_SEQUENCE_EDITOR": "true",
		"EDITOR":              "true",
	}
	if aria != "" {
		env["FIGARO_ARIA"] = aria
	}
	return env
}
