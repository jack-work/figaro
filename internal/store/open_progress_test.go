package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/internal/progress"
)

func TestAnUncleanOpenMovesTheDaemonsProgress(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "arias")
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.CreateForm("", patchSet(map[string]string{"name": "held"})); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".unclean"), []byte("open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, before := progress.Sample()
	b, err = NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, after := progress.Sample(); after == before {
		t.Fatal("an unclean open repaired without moving the progress counter")
	}
}
