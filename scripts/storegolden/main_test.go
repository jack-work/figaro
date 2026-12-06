package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// The golden is the store the last release shipped: recorded by
// scripts/release.sh at the cut and authenticated against that release's tag.
func TestTheStoreGoldenIsTheOneTheReleaseRecorded(t *testing.T) {
	root := filepath.Join("..", "..")
	flake, err := os.ReadFile(filepath.Join(root, "flake.nix"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ *version = "(\d+\.\d+\.\d+)";`).FindSubmatch(flake)
	if m == nil {
		t.Fatal("no release version in flake.nix")
	}
	g, err := load(filepath.Join(root, goldenPath))
	if err != nil {
		t.Fatal(err)
	}
	if g == nil {
		t.Fatalf("no store golden at %s", goldenPath)
	}
	if g.Version != string(m[1]) {
		t.Fatalf("the store golden was recorded at %s and flake.nix declares %s: only scripts/release.sh records it, at the cut", g.Version, m[1])
	}
	if exec.Command("git", "-C", root, "rev-parse", "--git-dir").Run() != nil {
		t.Skip("no git here: nothing to authenticate the golden against")
	}
	if err := authenticate(root, *g); err != nil {
		t.Fatal(err)
	}
}

// The first cut authenticates against a tag's source; the scan must read
// the constants the gate enforces, or that check proves nothing.
func TestTheScanReadsTheStoreThisBuildEnforces(t *testing.T) {
	got, err := scan(filepath.Join("..", "..", storeDir))
	if err != nil {
		t.Fatal(err)
	}
	if want := store.Fingerprint(); !reflect.DeepEqual(got, want) {
		t.Fatalf("scanned %+v, the build enforces %+v", got, want)
	}
}

func storeSource(gen int, channels string) string {
	return fmt.Sprintf("package store\n\nconst chanIR = \"ir\"\n\nconst storeVersion = %d\n\n"+
		"type channelSchema struct{ version int }\n\n"+
		"var channelSchemas = map[string]channelSchema{%s}\n", gen, channels)
}

var (
	shipped = rpc.StoreFingerprint{Generation: 3, Channels: map[string]int{"ir": 5, "form": 2}}
	source  = storeSource(3, `chanIR: {version: 5}, "form": {version: 2}`)
)

func with(f func(*rpc.StoreFingerprint)) rpc.StoreFingerprint {
	c := shipped
	c.Channels = map[string]int{}
	for k, v := range shipped.Channels {
		c.Channels[k] = v
	}
	c.Repairs = append([]string(nil), shipped.Repairs...)
	f(&c)
	return c
}

type repo struct {
	t    *testing.T
	root string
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

func (r repo) golden() golden {
	r.t.Helper()
	g, err := load(filepath.Join(r.root, goldenPath))
	if err != nil || g == nil {
		r.t.Fatalf("no golden: %v", err)
	}
	return *g
}

func (r repo) release(version string, now rpc.StoreFingerprint) {
	r.t.Helper()
	if err := cut(r.root, version, now, false); err != nil {
		r.t.Fatalf("cutting %s: %v", version, err)
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", version)
	r.git("tag", "v"+version)
}

func (r repo) recordUnreleased(version string, fp rpc.StoreFingerprint) {
	r.t.Helper()
	if err := save(filepath.Join(r.root, goldenPath), golden{Version: version, StoreFingerprint: fp}); err != nil {
		r.t.Fatal(err)
	}
}

// v0.1.0 shipped without a store golden, as v0.102.1 did; the lane records
// one beside it and the next cut checks it against the tag's source.
func bootstrapped(t *testing.T) repo {
	t.Helper()
	r := repo{t, t.TempDir()}
	r.git("init", "-q")
	r.write(storeDir+"/schema.go", source)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "0.1.0")
	r.git("tag", "v0.1.0")
	r.recordUnreleased("0.1.0", shipped)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "golden")
	return r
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

func TestAReleaseRecordsTheStoreGolden(t *testing.T) {
	r := bootstrapped(t)
	now := with(func(f *rpc.StoreFingerprint) { f.Repairs = []string{"quota-mirror"} })
	r.release("0.1.1", now)
	g := r.golden()
	if g.Version != "0.1.1" || !reflect.DeepEqual(g.StoreFingerprint, now) {
		t.Fatalf("the cut recorded %+v; want 0.1.1 with %+v", g, now)
	}
	if err := cut(r.root, "0.1.2", now, true); err != nil {
		t.Fatalf("the golden 0.1.1 recorded was refused at the next cut: %v", err)
	}
}

func TestAPatchOverAChannelBumpIsRefused(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1", shipped)
	bumped := with(func(f *rpc.StoreFingerprint) { f.Channels["ir"] = 6 })
	refused(t, cut(r.root, "0.1.2", bumped, true), "channel ir v5 -> v6")
	refused(t, cut(r.root, "0.1.2", bumped, false), "is a patch over a store change since 0.1.1")
	if g := r.golden(); g.Version != "0.1.1" {
		t.Fatalf("a refused cut rewrote the golden to %s", g.Version)
	}
	r.release("0.2.0", bumped)
	if g := r.golden(); g.Channels["ir"] != 6 {
		t.Fatalf("the minor over the bump recorded %+v", g)
	}
	if err := cut(r.root, "0.2.1", bumped, true); err != nil {
		t.Fatalf("a patch after the minor that carried the bump was refused: %v", err)
	}
}

func TestAPatchOverAGenerationRiseIsRefused(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1", shipped)
	refused(t, cut(r.root, "0.1.2", with(func(f *rpc.StoreFingerprint) { f.Generation = 4 }), true), "generation 3 -> 4")
}

func TestAPatchOverANewChannelIsRefused(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1", shipped)
	refused(t, cut(r.root, "0.1.2", with(func(f *rpc.StoreFingerprint) { f.Channels["ui"] = 1 }), true), "channel ui added at v1")
}

func TestARepairOnlyChangeIsAPatch(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1", shipped)
	repaired := with(func(f *rpc.StoreFingerprint) { f.Repairs = []string{"stamped-own-logs"} })
	if err := cut(r.root, "0.1.2", repaired, true); err != nil {
		t.Fatalf("a repair-only change was refused as a patch: %v", err)
	}
	r.release("0.1.2", repaired)
	if g := r.golden(); !reflect.DeepEqual(g.Repairs, []string{"stamped-own-logs"}) {
		t.Fatalf("the cut recorded repairs %v", g.Repairs)
	}
}

func TestTheCutRefusesAGoldenEditedToMatchABump(t *testing.T) {
	r := bootstrapped(t)
	r.release("0.1.1", shipped)
	bumped := with(func(f *rpc.StoreFingerprint) { f.Channels["ir"] = 6 })
	r.recordUnreleased("0.1.1", bumped)
	refused(t, cut(r.root, "0.1.2", bumped, true), "differs from the one v0.1.1 shipped")
}

func TestTheFirstCutRefusesAGoldenTheTagsSourceDidNotShip(t *testing.T) {
	r := bootstrapped(t)
	bumped := with(func(f *rpc.StoreFingerprint) { f.Channels["ir"] = 6 })
	r.recordUnreleased("0.1.0", bumped)
	refused(t, cut(r.root, "0.1.1", bumped, true), "is not the store v0.1.0 shipped")
}

func TestTheCutRefusesAMissingGolden(t *testing.T) {
	r := bootstrapped(t)
	if err := os.Remove(filepath.Join(r.root, goldenPath)); err != nil {
		t.Fatal(err)
	}
	refused(t, cut(r.root, "0.1.1", shipped, true), "no store golden")
}

func TestTheCutRefusesAGoldenWithNoTag(t *testing.T) {
	r := bootstrapped(t)
	r.recordUnreleased("0.1.5", shipped)
	refused(t, cut(r.root, "0.1.6", shipped, true), "there is no tag v0.1.5")
}
