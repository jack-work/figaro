package boot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

func TestAProviderKeyRewrittenToTheSameSizeAndMtimeIsReadAgain(t *testing.T) {
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	f := &providerAuthFile{loaded: loaded, name: "gw"}
	path := f.path()
	writeFile(t, path, "api_key = \"aaaa\"\n")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	pa, err := f.load()
	if err != nil || pa.APIKey != "aaaa" {
		t.Fatalf("first load: %q %v", pa.APIKey, err)
	}

	writeFile(t, path, "api_key = \"bbbb\"\n")
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	pa, err = f.load()
	if err != nil {
		t.Fatal(err)
	}
	if pa.APIKey != "bbbb" {
		t.Fatalf("the rewrite kept the old size and mtime and the load still answered %q", pa.APIKey)
	}
}

func TestAProviderKeyFileThatIsRemovedAnswersEmpty(t *testing.T) {
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	f := &providerAuthFile{loaded: loaded, name: "gw"}
	writeFile(t, f.path(), "api_key = \"aaaa\"\n")
	if pa, err := f.load(); err != nil || pa.APIKey != "aaaa" {
		t.Fatalf("first load: %q %v", pa.APIKey, err)
	}
	if err := os.Remove(f.path()); err != nil {
		t.Fatal(err)
	}
	pa, err := f.load()
	if err != nil || pa.APIKey != "" {
		t.Fatalf("removed file: %q %v", pa.APIKey, err)
	}
}
