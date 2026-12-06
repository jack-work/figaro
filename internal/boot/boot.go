// Package boot holds what the CLI and the daemon share before they diverge.
package boot

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	hushconfig "github.com/jack-work/hush/config"
	"github.com/jack-work/hush/managed"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/provider/routed"
)

func LoadConfig() (*config.Loaded, error) {
	dir := config.DefaultConfigDir()
	if changes, mErr := config.MigrateLegacyOutfits(dir); mErr != nil {
		slog.Warn("outfit migration", "dir", dir, "err", mErr)
	} else {
		for _, c := range changes {
			fmt.Fprintln(os.Stderr, "figaro: "+c)
		}
	}
	loaded, err := config.Load(dir)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	DeclareProviders(loaded)
	return loaded, nil
}

func DeclareProviders(loaded *config.Loaded) { routed.RegisterDeclared(loaded) }

var (
	hushInstance *managed.Hush
	hushOnce     sync.Once
	hushErr      error

	// PromptPassphrase is nil in the daemon, which has no terminal to ask on.
	PromptPassphrase func(h *managed.Hush, appName string) ([]byte, error)
)

// HushAgentTTL overrides hush's 30m default, which would kill the credential
// mid-run with no CLI activity to respawn the agent.
func HushAgentTTL() time.Duration {
	if v := os.Getenv("FIGARO_HUSH_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 24 * time.Hour
}

var errHushDirWithoutApp = errors.New("FIGARO_HUSH_DIR is set without FIGARO_HUSH_APP: an isolated vault would save its passphrase over the real keyring entry figaro:default")

var ErrHushAgentFromTestBinary = errors.New("refusing to start a hush agent from a test binary: the agent re-executes os.Executable(), which would rerun the tests and spawn again")

func IsTestBinary(exe string) bool {
	return strings.HasSuffix(strings.TrimSuffix(filepath.Base(exe), ".exe"), ".test")
}

func HushAppName() (string, error) {
	if app := os.Getenv("FIGARO_HUSH_APP"); app != "" {
		return app, nil
	}
	if os.Getenv("FIGARO_HUSH_DIR") != "" {
		return "", errHushDirWithoutApp
	}
	return "figaro", nil
}

func Hush() (*managed.Hush, error) {
	hushOnce.Do(func() {
		appName, err := HushAppName()
		if err != nil {
			hushErr = err
			return
		}
		ttl := HushAgentTTL()
		opts := managed.Options{
			AppName: appName,
			TTL:     ttl,
			// The re-exec'd agent reloads its own config; only
			// HUSH_TTL in its env carries the TTL.
			AgentEnv: []string{"HUSH_TTL=" + ttl.String()},
			PromptPassphrase: func() ([]byte, error) {
				if exe, err := os.Executable(); err == nil && IsTestBinary(exe) {
					return nil, fmt.Errorf("%w (%s)", ErrHushAgentFromTestBinary, filepath.Base(exe))
				}
				if pass := os.Getenv("FIGARO_HUSH_PASSPHRASE"); pass != "" && os.Getenv("FIGARO_HUSH_DIR") != "" {
					return []byte(pass), nil
				}
				if PromptPassphrase == nil {
					return nil, fmt.Errorf("vault locked and no terminal to ask on")
				}
				// The callback fires from EnsureReady, after
				// hushInstance is assigned.
				return PromptPassphrase(hushInstance, appName)
			},
		}
		// FIGARO_HUSH_DIR roots an embedded hush at one directory; a
		// sandbox cannot see the shared agent's socket.
		if dir := os.Getenv("FIGARO_HUSH_DIR"); dir != "" {
			opts.Mode = managed.ModeEmbedded
			opts.Dirs = &hushconfig.Dirs{
				ConfigDir:  filepath.Join(dir, "config"),
				StateDir:   filepath.Join(dir, "state"),
				RuntimeDir: filepath.Join(dir, "run"),
			}
		}
		hushInstance, hushErr = managed.New(opts)
	})
	if hushErr != nil {
		return nil, fmt.Errorf("hush: %w", hushErr)
	}
	return hushInstance, nil
}

func BuildFormTemplates() *template.Template {
	tmpls, err := form.LoadDefaultTemplates()
	if err != nil {
		slog.Warn("form templates load failed (disabled)", "err", err)
		return nil
	}
	layers := []string{config.DefaultConfigDir()}
	if loaded, err := config.Load(config.DefaultConfigDir()); err == nil {
		layers = loaded.Layers()
	}
	for _, layer := range layers {
		overrideDir := filepath.Join(layer, "form")
		if _, err := os.Stat(overrideDir); err != nil {
			continue
		}
		if t, err := form.LoadOverrideTemplates(tmpls, overrideDir); err == nil {
			tmpls = t
		} else {
			slog.Warn("form override templates (using defaults)", "dir", overrideDir, "err", err)
		}
	}
	return tmpls
}

func StateDir() string {
	if d := os.Getenv("FIGARO_STATE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "figaro")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "figaro")
}

func CacheDir() string {
	if d := os.Getenv("FIGARO_CACHE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return filepath.Join(d, "figaro")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "figaro")
}

// AriaRoot is the one spelling of the store directory; the startup notice silently
// degrades if a caller drifts.
func AriaRoot() string { return filepath.Join(StateDir(), "arias") }

func BindingsPath(runtimeDir string) string { return filepath.Join(runtimeDir, "bindings.json") }

func AngelusRuntimeDir() string {
	// FIGARO_RUNTIME_DIR is used as-is, with no "figaro" suffix.
	if d := os.Getenv("FIGARO_RUNTIME_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "figaro")
	}
	return filepath.Join(os.TempDir(), "figaro")
}

func AngelusSocketPath() string {
	return filepath.Join(AngelusRuntimeDir(), "angelus.sock")
}
