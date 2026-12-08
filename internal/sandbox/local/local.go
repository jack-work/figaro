package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/sandbox"
)

var DaemonEnvDenylist = []string{
	"_FIGARO_DAEMON",
	"HUSH_AGENT_CHILD",
	"HUSH_MANAGED_CONFIG_DIR",
	"HUSH_MANAGED_STATE_DIR",
	"HUSH_MANAGED_RUNTIME_DIR",
	"FIGARO_ARIA",
	"FIGARO_CALLER",
}

var HostConfigLayers = []string{"FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"}

func Environ() []string {
	denied := map[string]bool{}
	for _, k := range DaemonEnvDenylist {
		denied[k] = true
	}
	var out []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !denied[k] {
			out = append(out, kv)
		}
	}
	return out
}

func (p Provider) environ() []string {
	env := Environ()
	if !p.InBox {
		return env
	}
	return slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(HostConfigLayers, k)
	})
}

func MergeEnv(base []string, over map[string]string) []string {
	out := append([]string(nil), base...)
	for k, v := range over {
		i := 0
		for i < len(out) && !strings.HasPrefix(out[i], k+"=") {
			i++
		}
		if i == len(out) {
			out = append(out, "")
		}
		out[i] = k + "=" + v
	}
	return out
}

type Provider struct {
	Host  *Host
	InBox bool
}

func (p Provider) Open(_ context.Context, spec sandbox.Spec) (sandbox.Sandbox, error) {
	var cgroup func() (int, error)
	if p.Host != nil && p.Host.Tools != nil {
		tools, figaro := p.Host.Tools, spec.Figaro
		cgroup = func() (int, error) { return tools.FD(figaro) }
	}
	return New(p.Host, spec.Figaro, &Sandbox{
		Workspace: spec.Workspace,
		Cgroup:    cgroup,
		Env:       MergeEnv(p.environ(), spec.Env),
		Argv:      func(_, command string) []string { return []string{bashPath(), "-c", command} },
		Files:     FS{},
		Claims:    sandbox.Isolation{Provider: "local", Persistent: true},
	})
}

type Sandbox struct {
	Workspace string
	Env       []string
	Argv      func(dir, command string) []string
	Files     sandbox.FS
	Claims    sandbox.Isolation
	Cgroup    func() (int, error)
	sessions  sandbox.Sessions
	started   func()
}

func New(host *Host, scope string, s *Sandbox) (*Sandbox, error) {
	if info, err := s.Files.Stat(s.Workspace); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("sandbox: workspace %q is not a directory", s.Workspace)
	}
	s.sessions = host.Scoped(scope, func(req sandbox.ExecRequest) (sandbox.Process, error) {
		return s.Exec(context.Background(), req)
	})
	s.started = func() { host.started(scope) }
	return s, nil
}

func (s *Sandbox) Exec(ctx context.Context, req sandbox.ExecRequest) (sandbox.Process, error) {
	if req.Command == "" {
		return nil, fmt.Errorf("command is required")
	}
	dir := req.Cwd
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(s.Workspace, dir)
	}
	if info, err := s.Files.Stat(dir); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s: not a directory", dir)
	}
	fd := -1
	if s.Cgroup != nil {
		var err error
		if fd, err = s.Cgroup(); err != nil {
			return nil, fmt.Errorf("%w; [authz] peer_check = false runs tools unattributed", err)
		}
	}
	if s.started != nil {
		s.started()
	}
	return StartIn(ctx, s.Argv(dir, req.Command), dir, MergeEnv(s.Env, req.Env), req, fd)
}

func (s *Sandbox) Sessions() sandbox.Sessions   { return s.sessions }
func (s *Sandbox) FS() sandbox.FS               { return s.Files }
func (s *Sandbox) Isolation() sandbox.Isolation { return s.Claims }
func (s *Sandbox) Close() error                 { return nil }
