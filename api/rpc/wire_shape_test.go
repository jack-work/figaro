package rpc

import (
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/wireshape"
)

// Within one protocol the wire may grow but never lose, rename, retype or
// re-encode what the last release sent. Only scripts/release.sh records the
// golden, so a lane cannot regenerate a break away: it bumps ProtocolVersion.
func TestTheWireKeepsTheLastReleasesShape(t *testing.T) {
	path := filepath.Join("testdata", "wire_shape", "release.json")
	golden, err := wireshape.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if golden == nil {
		t.Fatalf("no wire golden at %s: scripts/release.sh records it at every cut; restore it from git", path)
	}
	now, err := wireshape.Scan(".")
	if err != nil {
		t.Fatal(err)
	}
	now.Protocol = ProtocolVersion
	if golden.Protocol != ProtocolVersion {
		t.Skipf("the golden is %s at protocol %d and this tree speaks %d: the next release records the new shape",
			golden.Version, golden.Protocol, ProtocolVersion)
	}
	if err := wireshape.Check(*golden, now); err != nil {
		t.Fatal(err)
	}
}
