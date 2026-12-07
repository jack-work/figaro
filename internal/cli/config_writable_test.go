package cli

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

func TestAConfigWriteIsRefusedWhenTheConfigIsABaseAlone(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	l := &config.Loaded{Bases: []string{"/nix/store/x-figaro-base"}, ReadOnly: true}
	err := refuseConfigWrite(l, "keys bind")
	if err == nil || !strings.Contains(err.Error(), "/nix/store/x-figaro-base") || !strings.Contains(err.Error(), "keys bind") {
		t.Fatalf("got %v", err)
	}
}

func TestAConfigWriteIsRefusedWhenWhoseDaemonCannotBeTold(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "1")
	if err := refuseConfigWrite(&config.Loaded{}, "provider login"); err == nil || !strings.Contains(err.Error(), "cannot be told") {
		t.Fatalf("got %v", err)
	}
}

func TestAConfigWriteGoesAheadWhenTheDaemonIsYours(t *testing.T) {
	run := t.TempDir()
	t.Setenv("FIGARO_RUNTIME_DIR", run)
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	if err := refuseConfigWrite(&config.Loaded{}, "keys bind"); err != nil {
		t.Fatalf("no daemon and self-spawn on: %v", err)
	}
	t.Setenv("FIGARO_NO_SELF_SPAWN", "1")
	ln, err := net.Listen("unix", filepath.Join(run, "angelus.sock"))
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	if err := refuseConfigWrite(&config.Loaded{}, "keys bind"); err != nil {
		t.Fatalf("a daemon socket you own: %v", err)
	}
}

func TestAConfigWriteIsRefusedWhenTheShellAndTheDaemonDisagreeOnTheLayers(t *testing.T) {
	cases := []struct {
		name        string
		cli, daemon map[string]string
		wantRefusal string
	}{
		{"same", map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/o"}, map[string]string{config.BaseEnv: "/b/", "FIGARO_CONFIG_DIR": "/o"}, ""},
		{"shell lacks the base", map[string]string{"FIGARO_CONFIG_DIR": "/o"}, map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/o"}, config.BaseEnv},
		{"another overlay", map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/x"}, map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/o"}, "never reads"},
		{"daemon names no dir", map[string]string{"FIGARO_CONFIG_DIR": "/x"}, map[string]string{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			was := daemonConfigEnv
			t.Cleanup(func() { daemonConfigEnv = was })
			daemonConfigEnv = func() (map[string]string, bool) { return tc.daemon, true }
			err := refuseConfigSkew(tc.cli)
			if tc.wantRefusal == "" && err != nil || tc.wantRefusal != "" && (err == nil || !strings.Contains(err.Error(), tc.wantRefusal)) {
				t.Fatalf("got %v, want %q", err, tc.wantRefusal)
			}
		})
	}
}

func TestPickConfigEnvKeepsOnlyTheConfigVariables(t *testing.T) {
	got := pickConfigEnv([]byte("API_KEY=secret\x00FIGARO_CONFIG_BASE=/b\x00FIGARO_CONFIG_DIR=/o\x00"))
	if len(got) != 2 || got["FIGARO_CONFIG_BASE"] != "/b" || got["FIGARO_CONFIG_DIR"] != "/o" {
		t.Fatalf("got %v", got)
	}
}

func TestAnUnsetShellConfigDirMatchesADaemonThatNamesTheDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("FIGARO_CONFIG_DIR", "")
	t.Setenv(config.BaseEnv, "/b")
	daemon := map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": filepath.Join(home, ".config", "figaro")}
	if err := configSkew(cliConfigEnv(), daemon); err != nil {
		t.Fatalf("an unset FIGARO_CONFIG_DIR tripped the check: %v", err)
	}
}

func TestAConfigVerbInADressedSessionReadsTheBaseAndTheOverlay(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	base, overlay := t.TempDir(), t.TempDir()
	t.Setenv(config.BaseEnv, base)
	t.Setenv("FIGARO_CONFIG_DIR", overlay)
	loaded, err := config.Load(config.DefaultConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReadOnly || loaded.ConfigDir != overlay {
		t.Fatalf("a dressed session reads read-only %v from %s", loaded.ReadOnly, loaded.ConfigDir)
	}
	was := daemonConfigEnv
	t.Cleanup(func() { daemonConfigEnv = was })
	daemonConfigEnv = func() (map[string]string, bool) {
		return map[string]string{config.BaseEnv: base, "FIGARO_CONFIG_DIR": overlay}, true
	}
	if err := refuseConfigWrite(loaded, "keys bind"); err != nil {
		t.Fatalf("a config verb in a dressed session: %v", err)
	}
	t.Setenv("FIGARO_CONFIG_DIR", "")
	if bare, err := config.Load(config.DefaultConfigDir()); err != nil || !bare.ReadOnly {
		t.Fatalf("a base without FIGARO_CONFIG_DIR is house mode: %v %v", bare, err)
	}
}

func TestTheLayerCheckComparesBasesAsTheLoaderReadsThem(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cli := map[string]string{config.BaseEnv: "rel", "FIGARO_CONFIG_DIR": "/o"}
	same := map[string]string{config.BaseEnv: filepath.Join(cwd, "rel"), "FIGARO_CONFIG_DIR": "/o"}
	if err := configSkew(cli, same); err != nil {
		t.Fatalf("a relative shell base equal to the daemon's absolute one tripped: %v", err)
	}
	fromDaemonCwd := map[string]string{config.BaseEnv: "rel", "FIGARO_CONFIG_DIR": "/o", daemonCwdKey: "/elsewhere"}
	if err := configSkew(cli, fromDaemonCwd); err == nil {
		t.Fatal("a daemon base relative to another cwd matched")
	}
}
