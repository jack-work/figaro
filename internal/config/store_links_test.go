package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func storeLinkedOverlay(t *testing.T) (overlay, store string) {
	t.Helper()
	store, overlay = t.TempDir(), t.TempDir()
	put(t, filepath.Join(store, "seat.toml"), "[system]\nmodel = \"m\"\n")
	put(t, filepath.Join(store, "config.toml"), "default_outfit = \"seat\"\n")
	if err := os.MkdirAll(filepath.Join(overlay, "outfits"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, l := range [][2]string{{"seat.toml", "outfits/seat.toml"}, {"config.toml", "config.toml"}} {
		if err := os.Symlink(filepath.Join(store, l[0]), filepath.Join(overlay, l[1])); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"seat.toml", "config.toml"} {
		if err := os.Chmod(filepath.Join(store, f), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(store, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(store, 0o755) })
	return overlay, store
}

func TestAStoreLinkedOverlayWithNoBaseLoadsAsItDidBefore(t *testing.T) {
	overlay, _ := storeLinkedOverlay(t)
	t.Setenv(BaseEnv, "")
	l, err := Load(overlay)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Bases) != 0 || l.ReadOnly || l.Config.DefaultOutfit != "seat" {
		t.Fatalf("bases %v read-only %v default %q", l.Bases, l.ReadOnly, l.Config.DefaultOutfit)
	}
	idx, err := l.OutfitIndex()
	if err != nil || idx["seat"] == nil {
		t.Fatalf("the linked outfit is not indexed: %v", err)
	}
	if err := l.RefuseBaseOwned("default_outfit"); err != nil {
		t.Fatalf("a flat config owns nothing as a base: %v", err)
	}
	if o := l.Origin("default_outfit"); o != filepath.Join(overlay, "config.toml") {
		t.Fatalf("origin %q", o)
	}
	if l.LayerOf(l.Origin("default_outfit")) != "overlay" {
		t.Fatal("a flat key is not labelled overlay")
	}
}

func TestAnEditOfAStoreLinkedFileNeitherWritesThroughNorReplacesTheLink(t *testing.T) {
	overlay, store := storeLinkedOverlay(t)
	path := filepath.Join(overlay, "config.toml")
	err := EditTOMLFile(path, 0o600, SetKey("other", "default_outfit"))
	if err == nil || !strings.Contains(err.Error(), "change it at its source") || strings.Contains(err.Error(), "base") {
		t.Fatalf("an edit of a link: %v", err)
	}
	if target, lerr := os.Readlink(path); lerr != nil || target != filepath.Join(store, "config.toml") {
		t.Fatalf("the link was replaced: %q %v", target, lerr)
	}
	if data, _ := os.ReadFile(filepath.Join(store, "config.toml")); string(data) != "default_outfit = \"seat\"\n" {
		t.Fatalf("the store file changed: %q", data)
	}
	if err := SetDefaultOutfit(path, "other"); err == nil {
		t.Fatal("default_outfit through a link succeeded")
	}
}

func TestNoGuardTripsWithTheOverlaySetAndNoBase(t *testing.T) {
	overlay, _ := storeLinkedOverlay(t)
	t.Setenv(BaseEnv, "")
	t.Setenv("FIGARO_CONFIG_DIR", overlay)
	if BaseDirs() != nil {
		t.Fatal("an empty base list names a base")
	}
	if _, err := Load(overlay); err != nil {
		t.Fatal(err)
	}
}
