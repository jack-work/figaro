package testfence

import (
	"os"
	"testing"
)

func TestInstallClearsAnInheritedConfigBaseAndItsOverlay(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	t.Setenv("FIGARO_CONFIG_DIR", "/home/u/.config/figaro")
	Install()
	for _, k := range []string{"FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"} {
		if v, set := os.LookupEnv(k); set {
			t.Fatalf("%s survived the fence: %q", k, v)
		}
	}
}

func TestInstallKeepsAConfigDirSetWithoutABase(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "")
	t.Setenv("FIGARO_CONFIG_DIR", "/tmp/a-helper-config")
	Install()
	if got := os.Getenv("FIGARO_CONFIG_DIR"); got != "/tmp/a-helper-config" {
		t.Fatalf("the fence cleared a FIGARO_CONFIG_DIR its test set for a helper: %q", got)
	}
}
