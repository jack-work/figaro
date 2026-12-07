package local

import (
	"strings"
	"testing"
)

func TestAToolDoesNotInheritTheDaemonsConfigLayers(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	t.Setenv("FIGARO_CONFIG_DIR", "/home/u/.config/figaro")
	t.Setenv("FIGARO_TOOL_CANARY", "kept")
	var kept bool
	for _, kv := range Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR":
			t.Fatalf("a tool sees %s", kv)
		case "FIGARO_TOOL_CANARY":
			kept = true
		}
	}
	if !kept {
		t.Fatal("canary: Environ dropped an ordinary variable")
	}
}
