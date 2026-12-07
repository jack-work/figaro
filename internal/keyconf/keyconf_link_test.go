package keyconf

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveWritesThroughALinkToAWritableFileAndKeepsTheLink(t *testing.T) {
	target := filepath.Join(t.TempDir(), "keys.toml")
	if err := os.WriteFile(target, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "keys.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	var after File
	after.Set("leader", "q", "queue-pit")
	if err := Save(link, File{}, after); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("the link was replaced: %q %v", got, err)
	}
	got, _, err := Load(link)
	if err != nil || got.Empty() {
		t.Fatalf("the binding did not land: %v", err)
	}
}
