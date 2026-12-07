package testfence

import (
	"os"
	"testing"
)

func TestInstallClearsAnInheritedConfigBaseAndOverlay(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	t.Setenv("FIGARO_CONFIG_DIR", "/home/u/.config/figaro")
	Install()
	for _, k := range []string{"FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"} {
		if v, set := os.LookupEnv(k); set {
			t.Fatalf("%s survived the fence: %q", k, v)
		}
	}
}
