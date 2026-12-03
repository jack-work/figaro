package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestValetServeCanonicalizesItsHides(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	v, err := valetFromFlags(filepath.Join(dir, "state"), "", "", "", link)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(v.Hide, real) || slices.Contains(v.Hide, link) {
		t.Errorf("hides %q, want %s in place of %s", v.Hide, real, link)
	}
}
