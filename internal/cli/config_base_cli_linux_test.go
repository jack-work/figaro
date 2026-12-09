//go:build linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A provider's service_token names a [service_tokens.<x>] entry, not a
// secret: the CLI loads a base that sets one. 0.103.3 refused it at every
// command, so plain figaro in Spain's container exited 1.
func TestTheCLILoadsABaseWhoseProviderNamesAServiceToken(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the figaro binary")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "figaro")
	buildFigaroAs(t, bin, "0.0.0-test")
	base := filepath.Join(root, "base")
	if err := os.MkdirAll(filepath.Join(base, "providers"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "providers", "gw.toml"), []byte("service_token = \"spain\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"home", "config", "state", "run", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "provider", "ls")
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + filepath.Join(root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"FIGARO_CONFIG_BASE=" + base,
		"FIGARO_STATE_DIR=" + filepath.Join(root, "state"),
		"FIGARO_RUNTIME_DIR=" + filepath.Join(root, "run"),
		"FIGARO_CACHE_DIR=" + filepath.Join(root, "cache"),
		"FIGARO_NO_SELF_SPAWN=1",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("figaro provider ls with the base: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "never holds a secret") {
		t.Fatalf("the base was refused:\n%s", out)
	}
}
