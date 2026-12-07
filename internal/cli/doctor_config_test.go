package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

func TestTheConfigReportNamesLayersAndNeverAValue(t *testing.T) {
	base, overlay := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config.toml"), []byte("default_outfit = \"seat\"\n[store]\nretention_mode = \"full\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(overlay, "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "providers", "x.toml"), []byte("api_key = \"s3cr3t-canary\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "config.toml"), []byte("[cli]\necho_prompt = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadLayers(overlay, []string{base}, false)
	if err != nil {
		t.Fatal(err)
	}
	was := daemonConfigEnv
	t.Cleanup(func() { daemonConfigEnv = was })
	daemonConfigEnv = func() (map[string]string, bool) { return nil, false }
	r := buildConfigReport(loaded, "home")
	var text bytes.Buffer
	printConfigReport(&text, r)
	js, _ := json.Marshal(r)
	for _, out := range []string{text.String(), string(js)} {
		if strings.Contains(out, "s3cr3t-canary") || strings.Contains(out, "seat") {
			t.Fatalf("a value leaked:\n%s", out)
		}
	}
	if !strings.Contains(text.String(), "3 set: 2 base, 0 profile, 1 overlay; 1 are start-only") {
		t.Fatalf("got\n%s", text.String())
	}
	if !strings.Contains(text.String(), "daemon  unknown") {
		t.Fatalf("got\n%s", text.String())
	}
}

func TestJudgeDaemonLayers(t *testing.T) {
	cli := map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/o"}
	if got := judgeDaemonLayers("house", cli, nil); got.Known {
		t.Fatalf("house: %+v", got)
	}
	if got := judgeDaemonLayers("home", cli, func() (map[string]string, bool) {
		return map[string]string{config.BaseEnv: "/b", "FIGARO_CONFIG_DIR": "/o"}, true
	}); !got.Same {
		t.Fatalf("same: %+v", got)
	}
	got := judgeDaemonLayers("home", cli, func() (map[string]string, bool) { return map[string]string{config.BaseEnv: "/other"}, true })
	if got.Same || !got.Known || !strings.Contains(got.Detail, "/other") {
		t.Fatalf("differs: %+v", got)
	}
}

func TestAFlatConfigReportIsOneLine(t *testing.T) {
	dir := t.TempDir()
	loaded, err := config.LoadLayers(dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	printConfigReport(&text, &configReport{Overlay: loaded.ConfigDir, Daemon: daemonLayers{Same: true, Known: true}})
	if !strings.HasPrefix(text.String(), "config  flat: one directory, "+dir+"\n") {
		t.Fatalf("got\n%s", text.String())
	}
}
