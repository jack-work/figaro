//go:build linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/store"
)

// A client under FIGARO_NO_SELF_SPAWN that finds no daemon refuses before it
// opens the vault: no hush.toml read, no lstat of the hush runtime dir. Both
// hush paths are traps that fail on access, so a vault opened before the
// refusal surfaces as a hush error instead of the refusal.
func TestNoSelfSpawnRefusesBeforeTheVaultIsOpened(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary; skipped under -short")
	}
	bin := smokeBinary(t)
	backend, _ := store.NewTestAria(t, "live", message.Patch{})
	_, liveDir := serveBackend(t, backend)

	const (
		noUnit      = "exit 1\n"
		stoppedUnit = "*\"show -p\"*) printf 'Id=figaro-fake.service\\nLoadState=loaded\\nActiveState=inactive\\nSubState=dead\\nMainPID=0\\nEnvironment=FIGARO_RUNTIME_DIR=%s\\n' ;;\n"
	)
	rows := []struct {
		name     string
		trap     string
		unit     string
		live     bool
		exitZero bool
		says     string
	}{
		{name: "cold, hush.toml trapped", trap: "config", unit: noUnit, says: "FIGARO_NO_SELF_SPAWN is set"},
		{name: "cold, hush runtime dir trapped", trap: "runtime", unit: noUnit, says: "FIGARO_NO_SELF_SPAWN is set"},
		{name: "stopped governing unit", trap: "both", unit: stoppedUnit, says: "figaro-fake.service is inactive"},
		{name: "live endpoint", trap: "both", unit: noUnit, live: true, exitZero: true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			tmp := filepath.Join(root, "tmp")
			run := filepath.Join(root, "run")
			fake := filepath.Join(root, "bin")
			calls := filepath.Join(root, "systemctl.calls")
			for _, d := range []string{home, tmp, run, fake} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if r.live {
				run = liveDir
			}

			hushToml := filepath.Join(home, ".config", "figaro", "hush", "hush.toml")
			hushRun := filepath.Join(tmp, fmt.Sprintf("figaro-hush-%d", os.Getuid()))
			if r.trap == "config" || r.trap == "both" {
				if err := os.MkdirAll(hushToml, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if r.trap == "runtime" || r.trap == "both" {
				if err := os.Mkdir(hushRun, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(hushRun, 0o777); err != nil {
					t.Fatal(err)
				}
			}

			unit := r.unit
			if strings.Contains(unit, "%s") {
				unit = fmt.Sprintf(unit, run)
			}
			script := "#!/bin/sh\necho \"$*\" >> \"" + calls + "\"\ncase \"$*\" in\n" +
				"*show-environment*) exit 0 ;;\n"
			if unit == noUnit {
				script += "esac\n" + noUnit
			} else {
				script += unit + "*) exit 1 ;;\nesac\n"
			}
			if err := os.WriteFile(filepath.Join(fake, "systemctl"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			cmd := limitedCommand(t, bin, "ls", "-j")
			cmd.Env = []string{
				"PATH=" + fake + string(os.PathListSeparator) + "/usr/bin:/bin",
				"HOME=" + home,
				"TMPDIR=" + tmp,
				"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
				"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
				"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
				"DBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(root, "no-bus"),
				"FIGARO_RUNTIME_DIR=" + run,
				"FIGARO_STATE_DIR=" + filepath.Join(root, "state"),
				"FIGARO_CACHE_DIR=" + filepath.Join(root, "cache"),
				"FIGARO_CONFIG_DIR=" + filepath.Join(root, "config"),
				"FIGARO_SYSTEMD_UNIT=figaro-fake.service",
				"FIGARO_NO_SELF_SPAWN=1",
			}
			out, err := cmd.CombinedOutput()
			if r.exitZero && err != nil {
				t.Fatalf("exit %v:\n%s", err, out)
			}
			if !r.exitZero && err == nil {
				t.Fatalf("exited 0:\n%s", out)
			}
			if !strings.Contains(string(out), r.says) {
				t.Fatalf("output never said %q:\n%s", r.says, out)
			}
			for _, hush := range []string{"hush", "read config", "refusing to use it"} {
				if strings.Contains(string(out), hush) {
					t.Fatalf("the vault was opened (%q):\n%s", hush, out)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "run", "angelus.sock")); err == nil {
				t.Fatal("a daemon came up")
			}
			log, _ := os.ReadFile(calls)
			for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
				for _, f := range strings.Fields(line) {
					if f == "start" {
						t.Fatalf("started the unit under FIGARO_NO_SELF_SPAWN: %q", line)
					}
				}
			}
		})
	}
}
