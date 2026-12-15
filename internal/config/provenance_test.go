package config

import (
	"path/filepath"
	"testing"
)

func TestEveryKeyIsLabelledWithTheLayerThatSetsIt(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "config_profile = \"work\"\n[endpoint]\noutbox_budget_mib = 10\n")
	put(t, filepath.Join(r.b1, "profiles", "work", "config.toml"), "default_outfit = \"work\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[authz]\npolicy = \"p.toml\"\n")
	got := map[string]KeyOrigin{}
	for _, k := range r.load(t).KeyOrigins() {
		got[k.Key] = k
	}
	for key, want := range map[string]string{"endpoint.outbox_budget_mib": "base", "default_outfit": "profile", "authz.policy": "overlay"} {
		if got[key].Layer != want {
			t.Errorf("%s: layer %q, want %q", key, got[key].Layer, want)
		}
	}
	if !got["endpoint.outbox_budget_mib"].StartOnly || got["authz.policy"].StartOnly {
		t.Error("start-only flags are wrong")
	}
	if !got["default_outfit"].BaseOwned || got["authz.policy"].BaseOwned {
		t.Error("base-owned flags are wrong")
	}
}

func TestIsStartOnlyMatchesWholeSegments(t *testing.T) {
	for key, want := range map[string]bool{"endpoint.web": true, "authz.peercred.uids": true, "store": true, "authz.policy": false, "default_outfit": false, "endpointer": false} {
		if IsStartOnly(key) != want {
			t.Errorf("%s: %v", key, !want)
		}
	}
}

func TestAFlatConfigNamesOnlyTheKeysItSets(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "config.toml"), "default_outfit = \"x\"\n")
	l, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ks := l.KeyOrigins(); len(ks) != 1 || ks[0].Key != "default_outfit" {
		t.Fatalf("got %+v", ks)
	}
	if l.Origin("endpoint") != "" {
		t.Fatal("an unset key has an origin")
	}
}

func TestAWholeFileInTwoLayersIsAShadow(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "keys.toml"), "")
	if s := r.load(t).Shadows(); len(s) != 0 {
		t.Fatalf("one copy is no shadow: %+v", s)
	}
	put(t, filepath.Join(r.overlay, "keys.toml"), "")
	put(t, filepath.Join(r.b1, "troupes", "t.toml"), "")
	put(t, filepath.Join(r.overlay, "troupes", "t.toml"), "")
	s := r.load(t).Shadows()
	if len(s) != 2 || s[0].Wins != filepath.Join(r.overlay, "keys.toml") || s[0].Hidden[0] != filepath.Join(r.b1, "keys.toml") {
		t.Fatalf("got %+v", s)
	}
}

func TestACredoInTwoLayersIsAShadow(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "credo.md"), "base")
	put(t, filepath.Join(r.overlay, "credo.md"), "mine")
	for _, s := range r.load(t).Shadows() {
		if s.Name == "credo.md" && s.Wins == filepath.Join(r.overlay, "credo.md") {
			return
		}
	}
	t.Fatal("credo.md shadow not named")
}
