package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/jack-work/figaro/api/wireshape"
)

// The golden is the shape the last release shipped: recorded by
// scripts/release.sh with the version flake.nix declares, and byte for byte
// the file that release's tag carries. A lane that regenerates it fails here.
func TestTheWireGoldenIsTheOneTheReleaseRecorded(t *testing.T) {
	root := filepath.Join("..", "..")
	flake, err := os.ReadFile(filepath.Join(root, "flake.nix"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ *version = "(\d+\.\d+\.\d+)";`).FindSubmatch(flake)
	if m == nil {
		t.Fatal("no release version in flake.nix")
	}
	version := string(m[1])
	path := filepath.Join(root, goldenPath)
	golden, err := wireshape.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if golden == nil {
		t.Fatalf("no wire golden at %s", goldenPath)
	}
	if golden.Version != version {
		t.Fatalf("the wire golden was recorded at %s and flake.nix declares %s: only scripts/release.sh records it, at the cut", golden.Version, version)
	}
	tagged, err := exec.Command("git", "-C", root, "show", "v"+version+":"+goldenPath).Output()
	if err != nil {
		t.Skipf("v%s carries no wire golden here (%v): nothing to compare", version, err)
	}
	if raw, _ := os.ReadFile(path); !bytes.Equal(raw, tagged) {
		t.Fatalf("%s differs from the one v%s shipped: restore it with git checkout v%s -- %s", goldenPath, version, version, goldenPath)
	}
}
