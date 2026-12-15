package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/wireshape"
)

// The golden is the shape the last release shipped: recorded by
// scripts/release.sh with the version flake.nix declares, and authenticated
// against that release's tag. A lane that regenerates it fails here.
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
	golden, err := wireshape.Load(filepath.Join(root, goldenPath))
	if err != nil {
		t.Fatal(err)
	}
	if golden == nil {
		t.Fatalf("no wire golden at %s", goldenPath)
	}
	if golden.Version != version {
		t.Fatalf("the wire golden was recorded at %s and flake.nix declares %s: only scripts/release.sh records it, at the cut", golden.Version, version)
	}
	if exec.Command("git", "-C", root, "rev-parse", "--git-dir").Run() != nil {
		t.Skip("no git here: nothing to authenticate the golden against")
	}
	if err := authenticate(root, *golden); err != nil {
		t.Fatal(err)
	}
}

var hello = fmt.Sprintf("package rpc\n\nconst ProtocolVersion = %d\n", rpc.ProtocolVersion)

const (
	viewKept  = "package rpc\n\ntype ViewAction struct {\n\tAction string `json:\"action\"`\n}\n"
	viewMoved = "package rpc\n\ntype ViewAction struct {\n\tAction string `json:\"act\"`\n}\n"
)

type repo struct {
	t    *testing.T
	root string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	r := repo{t, t.TempDir()}
	r.git("init", "-q")
	r.write("api/rpc/hello.go", hello)
	r.write("api/rpc/view.go", viewKept)
	return r
}

func (r repo) git(args ...string) {
	r.t.Helper()
	c := exec.Command("git", append([]string{"-C", r.root, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	if out, err := c.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r repo) write(rel, body string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r repo) release(version string) {
	r.t.Helper()
	if err := cut(r.root, version, false); err != nil {
		r.t.Fatalf("cutting %s: %v", version, err)
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", version)
	r.git("tag", "v"+version)
}

func (r repo) recordGoldenUnreleased(version string) {
	r.t.Helper()
	now, err := wireshape.Scan(filepath.Join(r.root, "api", "rpc"))
	if err != nil {
		r.t.Fatal(err)
	}
	now.Protocol = rpc.ProtocolVersion
	now.Version = version
	if err := wireshape.Save(filepath.Join(r.root, goldenPath), now); err != nil {
		r.t.Fatal(err)
	}
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the cut was accepted; want it refused with %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refused for the wrong reason: %v; want %q", err, want)
	}
}

func bootstrapped(t *testing.T) repo {
	t.Helper()
	r := newRepo(t)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "0.1.0")
	r.git("tag", "v0.1.0")
	r.recordGoldenUnreleased("0.1.0")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "golden")
	return r
}

func TestTheFirstCutAuthenticatesTheGoldenAgainstTheTagsSource(t *testing.T) {
	r := bootstrapped(t)
	if err := cut(r.root, "0.1.1", true); err != nil {
		t.Fatalf("an honest golden over a tag without one was refused: %v", err)
	}
	r.release("0.1.1")
	if err := cut(r.root, "0.1.2", true); err != nil {
		t.Fatalf("the golden 0.1.1 recorded was refused at the next cut: %v", err)
	}
}

func TestTheFirstCutRefusesAGoldenTheTagsSourceDidNotShip(t *testing.T) {
	r := bootstrapped(t)
	r.write("api/rpc/view.go", viewMoved)
	r.recordGoldenUnreleased("0.1.0")
	refused(t, cut(r.root, "0.1.1", true), "is not the wire v0.1.0 shipped")
}

// The Knight's simulation: a released golden, then a lane renames
// ViewAction.action and edits release.json to match.
func TestTheCutRefusesAGoldenEditedToMatchARename(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1")
	r.write("api/rpc/view.go", viewMoved)
	r.recordGoldenUnreleased("0.1.1")
	refused(t, cut(r.root, "0.1.2", true), "differs from the one v0.1.1 shipped")
	refused(t, cut(r.root, "0.1.2", false), "differs from the one v0.1.1 shipped")
}

func TestTheCutRefusesAGoldenWithNoTag(t *testing.T) {
	r := bootstrapped(t)
	r.recordGoldenUnreleased("0.1.5")
	refused(t, cut(r.root, "0.1.6", true), "there is no tag v0.1.5")
}

func TestTheCutRefusesAMissingGolden(t *testing.T) {
	r := bootstrapped(t)
	if err := os.Remove(filepath.Join(r.root, goldenPath)); err != nil {
		t.Fatal(err)
	}
	refused(t, cut(r.root, "0.1.1", true), "no wire golden")
}

func TestTheCutRefusesATagWithNeitherGoldenNorSource(t *testing.T) {
	r := newRepo(t)
	r.write("README", "x\n")
	r.git("add", "README")
	r.git("commit", "-q", "-m", "empty")
	r.git("tag", "v0.1.0")
	r.recordGoldenUnreleased("0.1.0")
	refused(t, cut(r.root, "0.1.1", true), "v0.1.0 carries no wire golden and its api/rpc could not be read")
}
