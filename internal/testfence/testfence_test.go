package testfence

import (
	"os"
	"testing"
)

func TestInstallClearsAnInheritedConfigBase(t *testing.T) {
	t.Setenv("FIGARO_CONFIG_BASE", "/nix/store/x-figaro-base")
	Install()
	if v, set := os.LookupEnv("FIGARO_CONFIG_BASE"); set {
		t.Fatalf("FIGARO_CONFIG_BASE survived the fence: %q", v)
	}
}
