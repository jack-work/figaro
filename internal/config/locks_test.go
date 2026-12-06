package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestALockedTableRejectsAnOverlayAtLoad(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, ".locked"), "table:authz\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[authz]\npolicy = \"other\"\n")
	_, err := LoadLayers(r.overlay, []string{r.b1}, false)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(r.b1, ".locked")) {
		t.Fatalf("got %v", err)
	}
}

func TestAPolicyLockCoversItsPathToo(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, ".locked"), "file:policy.toml\n")
	l := r.load(t)
	if err := l.RefuseLocked("key:authz.policy"); err == nil {
		t.Fatal("policy path is writable despite the file lock")
	}
}

func TestANonOutfitLockInAnOutfitRootIsNotAnOutfitName(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "outfits/.locked"), "file:keys.toml\ntable:authz\noutfit:seat\n")
	put(t, filepath.Join(r.b1, "outfits/seat.toml"), "[system]\nmodel=\"a\"\n")
	l := r.load(t)
	if err := l.RefuseLocked("file:keys.toml"); err == nil {
		t.Fatal("keys lock missed")
	}
	idx, err := l.OutfitIndex()
	if err != nil {
		t.Fatal(err)
	}
	if idx["seat"] == nil || idx["seat"].LockedBy == "" {
		t.Fatal("prefixed outfit lock missed")
	}
	if idx["file:keys.toml"] != nil {
		t.Fatal("file lock indexed as outfit")
	}
}

func TestALockedProviderRejectsAnOverlayAtLoad(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, ".locked"), "provider:gateway\n")
	put(t, filepath.Join(r.overlay, "providers/gateway.toml"), "base_url=\"http://x\"\n")
	_, err := LoadLayers(r.overlay, []string{r.b1}, false)
	if err == nil {
		t.Fatal("locked provider overlay accepted")
	}
}
