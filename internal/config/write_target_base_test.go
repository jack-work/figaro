package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAFileLinkFromTheOverlayIntoAWritableBaseIsRefused(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_outfit = \"seat\"\n")
	if err := os.Symlink(filepath.Join(r.b1, "config.toml"), filepath.Join(r.overlay, "config.toml")); err != nil {
		t.Fatal(err)
	}
	l := r.load(t)
	err := l.SetDefaultOutfit("other")
	if err == nil || !strings.Contains(err.Error(), "config base") {
		t.Fatalf("a write through a link into a base: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(r.b1, "config.toml")); string(data) != "default_outfit = \"seat\"\n" {
		t.Fatalf("the base changed: %q", data)
	}
}

func TestADirectoryLinkFromTheOverlayIntoAWritableBaseIsRefused(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "base_url = \"http://base\"\n")
	if err := os.Symlink(filepath.Join(r.b1, "providers"), filepath.Join(r.overlay, "providers")); err != nil {
		t.Fatal(err)
	}
	l := r.load(t)
	err := l.EditTOMLFile(l.ProviderAuthPath("gw"), 0o600, SetKey("AGE-ENC[x]", "api_key"))
	if err == nil || !strings.Contains(err.Error(), "config base") {
		t.Fatalf("a write through a directory link into a base: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(r.b1, "providers", "gw.toml")); string(data) != "base_url = \"http://base\"\n" {
		t.Fatalf("the base changed: %q", data)
	}
}

func TestADirectoryLinkIntoTheStoreSaysToChangeItAtItsSource(t *testing.T) {
	store := t.TempDir()
	was := nixStore
	nixStore = store + string(filepath.Separator)
	t.Cleanup(func() { nixStore = was })
	put(t, filepath.Join(store, "providers", "gw.toml"), "base_url = \"x\"\n")
	overlay := t.TempDir()
	if err := os.Symlink(filepath.Join(store, "providers"), filepath.Join(overlay, "providers")); err != nil {
		t.Fatal(err)
	}
	l := &Loaded{ConfigDir: overlay}
	err := l.EditTOMLFile(l.ProviderAuthPath("gw"), 0o600, SetKey("y", "base_url"))
	if err == nil || !strings.Contains(err.Error(), "change it at its source") {
		t.Fatalf("got %v", err)
	}
}

func TestAPlainReadOnlyOverlayFileIsRefusedAsBefore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	put(t, path, "default_outfit = \"seat\"\n")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	err := (&Loaded{ConfigPath: path}).SetDefaultOutfit("other")
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("a read-only overlay file was replaced: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "default_outfit = \"seat\"\n" {
		t.Fatalf("the file changed: %q", data)
	}
}

func TestADanglingLinkIsRefusedRatherThanItsTargetCreated(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "keys.toml")
	missing := filepath.Join(t.TempDir(), "gone", "keys.toml")
	if err := os.Symlink(missing, link); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Loaded{}).WriteTarget(link); err == nil || !strings.Contains(err.Error(), "does not resolve") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the link's target was created")
	}
}

func TestTheLegacyMigrationWritesNothingWhenTheConfigIsABaseAlone(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.overlay, "config.toml"), "default_loadout = \"seat\"\n")
	t.Setenv(BaseEnv, r.b1)
	t.Setenv("FIGARO_CONFIG_DIR", "")
	if _, err := MigrateLegacyOutfits(r.overlay); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(r.overlay, "config.toml")); string(data) != "default_loadout = \"seat\"\n" {
		t.Fatalf("migrated in house mode: %q", data)
	}
}

func TestTheLegacyMigrationWillNotWriteThroughALinkIntoABase(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_loadout = \"seat\"\n")
	if err := os.Symlink(filepath.Join(r.b1, "config.toml"), filepath.Join(r.overlay, "config.toml")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(BaseEnv, r.b1)
	t.Setenv("FIGARO_CONFIG_DIR", r.overlay)
	if _, err := MigrateLegacyOutfits(r.overlay); err == nil {
		t.Fatal("the migration wrote through a link into a base")
	}
	if data, _ := os.ReadFile(filepath.Join(r.b1, "config.toml")); string(data) != "default_loadout = \"seat\"\n" {
		t.Fatalf("the base changed: %q", data)
	}
}

func TestABaseNamedThroughALinkStillGuardsItsFiles(t *testing.T) {
	real := filepath.Join(t.TempDir(), "base")
	put(t, filepath.Join(real, "config.toml"), "default_outfit = \"seat\"\n")
	named := filepath.Join(t.TempDir(), "base-link")
	if err := os.Symlink(real, named); err != nil {
		t.Fatal(err)
	}
	overlay := t.TempDir()
	if err := os.Symlink(filepath.Join(real, "config.toml"), filepath.Join(overlay, "config.toml")); err != nil {
		t.Fatal(err)
	}
	l := &Loaded{ConfigDir: overlay, ConfigPath: filepath.Join(overlay, "config.toml"), Bases: []string{named}}
	if err := l.SetDefaultOutfit("other"); err == nil || !strings.Contains(err.Error(), "config base") {
		t.Fatalf("got %v", err)
	}
}

func TestABaseDoesNotGuardASiblingThatSharesItsNamePrefix(t *testing.T) {
	root := t.TempDir()
	base, sibling := filepath.Join(root, "b1"), filepath.Join(root, "b12")
	put(t, filepath.Join(base, "config.toml"), "")
	put(t, filepath.Join(sibling, "config.toml"), "default_outfit = \"seat\"\n")
	l := &Loaded{ConfigPath: filepath.Join(sibling, "config.toml"), Bases: []string{base}}
	if err := l.SetDefaultOutfit("other"); err != nil {
		t.Fatalf("a sibling of a base was refused: %v", err)
	}
}

func TestWithinDirFoldsCaseWhereTheFilesystemDoes(t *testing.T) {
	if !withinDir("/Users/U/Base/config.toml", "/users/u/base", true) {
		t.Fatal("a case-folding filesystem let a differently cased path out of its base")
	}
	if withinDir("/home/u/Base/config.toml", "/home/u/base", false) {
		t.Fatal("a case-sensitive filesystem folded case")
	}
	if withinDir("/a/b12/x", "/a/b1", true) {
		t.Fatal("a name prefix matched")
	}
}

func TestTheStoreCheckFoldsCaseWhereTheFilesystemDoes(t *testing.T) {
	was, wasFold := nixStore, foldsCase
	t.Cleanup(func() { nixStore, foldsCase = was, wasFold })
	store := t.TempDir()
	nixStore, foldsCase = strings.ToUpper(store)+string(filepath.Separator), true
	path := filepath.Join(store, "config.toml")
	put(t, path, "")
	if _, err := (&Loaded{}).WriteTarget(path); err == nil || !strings.Contains(err.Error(), "Nix store") {
		t.Fatalf("a differently cased store path passed: %v", err)
	}
}
