package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/wireshape"
)

const goldenPath = "api/rpc/testdata/wire_shape/release.json"

func main() {
	version := flag.String("version", "", "the release being cut, X.Y.Z")
	check := flag.Bool("check", false, "refuse or accept the cut without writing the golden")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/wiregolden -version X.Y.Z [-check]   (from the repo root; scripts/release.sh runs it)")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *version == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := cut(".", *version, *check); err != nil {
		fmt.Fprintln(os.Stderr, "wiregolden:", err)
		os.Exit(1)
	}
}

func cut(root, version string, check bool) error {
	path := filepath.Join(root, goldenPath)
	golden, err := wireshape.Load(path)
	if err != nil {
		return err
	}
	if golden == nil {
		return fmt.Errorf("no wire golden at %s: restore it from the last release's tag", goldenPath)
	}
	if err := authenticate(root, *golden); err != nil {
		return err
	}
	now, err := wireshape.Scan(filepath.Join(root, "api", "rpc"))
	if err != nil {
		return err
	}
	now.Protocol = rpc.ProtocolVersion
	next, err := wireshape.Cut(golden, now, version)
	if err != nil || check {
		return err
	}
	return wireshape.Save(path, next)
}

func authenticate(root string, golden wireshape.Shape) error {
	tag := "v" + golden.Version
	if err := git(root, nil, "rev-parse", "--verify", "--quiet", tag+"^{commit}"); err != nil {
		return fmt.Errorf("the wire golden claims %s, and there is no tag %s to check it against", golden.Version, tag)
	}
	var tagged bytes.Buffer
	if git(root, &tagged, "show", tag+":"+goldenPath) == nil {
		raw, err := os.ReadFile(filepath.Join(root, goldenPath))
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, tagged.Bytes()) {
			return fmt.Errorf("%s differs from the one %s shipped: only a release records it; restore it with git checkout %s -- %s", goldenPath, tag, tag, goldenPath)
		}
		return nil
	}
	shipped, err := shapeAt(root, tag)
	if err != nil {
		return fmt.Errorf("%s carries no wire golden and its api/rpc could not be read: %w", tag, err)
	}
	golden.Version = ""
	if !reflect.DeepEqual(golden, shipped) {
		return fmt.Errorf("%s is not the wire %s shipped (scanned from its api/rpc): restore it from git", goldenPath, tag)
	}
	return nil
}

var protocolLine = regexp.MustCompile(`(?m)^const ProtocolVersion = (\d+)$`)

func shapeAt(root, tag string) (wireshape.Shape, error) {
	dir, err := os.MkdirTemp("", "wiregolden-")
	if err != nil {
		return wireshape.Shape{}, err
	}
	defer os.RemoveAll(dir)
	var tar bytes.Buffer
	if err := git(root, &tar, "archive", "--format=tar", tag, "api/rpc"); err != nil {
		return wireshape.Shape{}, err
	}
	x := exec.Command("tar", "-x", "-C", dir)
	x.Stdin = &tar
	if out, err := x.CombinedOutput(); err != nil {
		return wireshape.Shape{}, fmt.Errorf("tar: %v: %s", err, out)
	}
	src := filepath.Join(dir, "api", "rpc")
	s, err := wireshape.Scan(src)
	if err != nil {
		return wireshape.Shape{}, err
	}
	v, err := protocolVersionIn(src)
	if err != nil {
		return wireshape.Shape{}, fmt.Errorf("%s: %w", tag, err)
	}
	s.Protocol = v
	return s, nil
}

func protocolVersionIn(dir string) (int, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return 0, err
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return 0, err
		}
		if m := protocolLine.FindSubmatch(src); m != nil {
			return strconv.Atoi(string(m[1]))
		}
	}
	return 0, errors.New("no ProtocolVersion in api/rpc")
}

func git(root string, out *bytes.Buffer, args ...string) error {
	c := exec.Command("git", append([]string{"-C", root}, args...)...)
	if out != nil {
		c.Stdout = out
	}
	return c.Run()
}
