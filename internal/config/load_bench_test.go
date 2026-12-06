package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeBenchConfig(b *testing.B, dir string) {
	b.Helper()
	files := map[string]string{
		"config.toml":            "default_outfit = \"bench\"\n\n[cli]\necho_prompt = true\nstatus_line = true\n\n[store]\nsegment_size = 2097152\n\n[telemetry]\nlevel = \"warn\"\n",
		"providers/gateway.toml": "base_url = \"http://127.0.0.1:9/v1\"\n",
		"outfits/bench.toml":     "[system]\nmodel = \"auto\"\n",
	}
	for i := 0; i < 40; i++ {
		files[fmt.Sprintf("outfits/o%d.toml", i)] = "[system]\nmodel = \"auto\"\n"
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadFlat(b *testing.B) {
	dir := b.TempDir()
	writeBenchConfig(b, dir)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l, err := Load(dir)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := l.OutfitIndex(); err != nil {
			b.Fatal(err)
		}
	}
}
