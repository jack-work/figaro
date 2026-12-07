package local

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/sandbox"
)

func envOf(t *testing.T, p Provider) map[string]string {
	t.Helper()
	sb, err := p.Open(context.Background(), sandbox.Spec{Figaro: "f", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, kv := range sb.(*Sandbox).Env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestALocalToolSeesTheDaemonsConfigLayers(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	t.Setenv("FIGARO_CONFIG_DIR", "/srv/figaro/config")
	env := envOf(t, Provider{})
	if env["FIGARO_CONFIG_BASE"] != "/nix/store/x-figaro-base" || env["FIGARO_CONFIG_DIR"] != "/srv/figaro/config" {
		t.Fatalf("a local tool lost the daemon's layers: base %q dir %q", env["FIGARO_CONFIG_BASE"], env["FIGARO_CONFIG_DIR"])
	}
}

func TestABoxToolDoesNotSeeTheHostsConfigLayers(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	t.Setenv("FIGARO_CONFIG_DIR", "/srv/figaro/config")
	t.Setenv("FIGARO_TOOL_CANARY", "kept")
	env := envOf(t, Provider{InBox: true})
	for _, k := range []string{"FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"} {
		if v, ok := env[k]; ok {
			t.Fatalf("a box tool sees %s=%s", k, v)
		}
	}
	if env["FIGARO_TOOL_CANARY"] != "kept" {
		t.Fatal("canary: the box environment dropped an ordinary variable")
	}
}
