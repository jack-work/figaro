package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/wireshape"
	"github.com/jack-work/figaro/internal/store"
)

const (
	goldenPath = "internal/store/testdata/store_shape/release.json"
	storeDir   = "internal/store"
)

type golden struct {
	Version string `json:"version"`
	rpc.StoreFingerprint
}

func main() {
	version := flag.String("version", "", "the release being cut, X.Y.Z")
	check := flag.Bool("check", false, "refuse or accept the cut without writing the golden")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/storegolden -version X.Y.Z [-check]   (from the repo root; scripts/release.sh runs it)")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *version == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := cut(".", *version, store.Fingerprint(), *check); err != nil {
		fmt.Fprintln(os.Stderr, "storegolden:", err)
		os.Exit(1)
	}
}

func cut(root, version string, now rpc.StoreFingerprint, check bool) error {
	path := filepath.Join(root, goldenPath)
	last, err := load(path)
	if err != nil {
		return err
	}
	if last == nil {
		return fmt.Errorf("no store golden at %s: restore it from the last release's tag", goldenPath)
	}
	if err := authenticate(root, *last); err != nil {
		return err
	}
	kind, err := wireshape.CutKind(last.Version, version)
	if err != nil {
		return err
	}
	if rose := rises(last.StoreFingerprint, now); kind == "patch" && len(rose) > 0 {
		return fmt.Errorf("%s is a patch over a store change since %s:\n  %s\n"+
			"An older build refuses or misreads a store this one writes. A break of wire, store, config or CLI is a minor",
			version, last.Version, strings.Join(rose, "\n  "))
	}
	if check {
		return nil
	}
	return save(path, golden{Version: version, StoreFingerprint: now})
}

func rises(last, now rpc.StoreFingerprint) []string {
	var out []string
	if now.Generation != last.Generation {
		out = append(out, fmt.Sprintf("generation %d -> %d", last.Generation, now.Generation))
	}
	for _, key := range slices.Sorted(maps.Keys(now.Channels)) {
		name := strings.TrimSuffix(key, "/")
		was, ok := last.Channels[key]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("channel %s added at v%d", name, now.Channels[key]))
		case was != now.Channels[key]:
			out = append(out, fmt.Sprintf("channel %s v%d -> v%d", name, was, now.Channels[key]))
		}
	}
	return out
}

func authenticate(root string, g golden) error {
	tag := "v" + g.Version
	if err := git(root, nil, "rev-parse", "--verify", "--quiet", tag+"^{commit}"); err != nil {
		return fmt.Errorf("the store golden claims %s, and there is no tag %s to check it against", g.Version, tag)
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
	shipped, err := fingerprintAt(root, tag)
	if err != nil {
		return fmt.Errorf("%s carries no store golden and its %s could not be read: %w", tag, storeDir, err)
	}
	if g.Generation != shipped.Generation || !maps.Equal(g.Channels, shipped.Channels) {
		return fmt.Errorf("%s is not the store %s shipped (generation %d, channels %v, read from its %s): restore it from git",
			goldenPath, tag, shipped.Generation, shipped.Channels, storeDir)
	}
	return nil
}

func fingerprintAt(root, tag string) (rpc.StoreFingerprint, error) {
	dir, err := os.MkdirTemp("", "storegolden-")
	if err != nil {
		return rpc.StoreFingerprint{}, err
	}
	defer os.RemoveAll(dir)
	var tar bytes.Buffer
	if err := git(root, &tar, "archive", "--format=tar", tag, storeDir); err != nil {
		return rpc.StoreFingerprint{}, err
	}
	x := exec.Command("tar", "-x", "-C", dir)
	x.Stdin = &tar
	if out, err := x.CombinedOutput(); err != nil {
		return rpc.StoreFingerprint{}, fmt.Errorf("tar: %v: %s", err, out)
	}
	return scan(filepath.Join(dir, storeDir))
}

type emptyImports struct{}

func (emptyImports) Import(path string) (*types.Package, error) {
	p := types.NewPackage(path, filepath.Base(path))
	p.MarkComplete()
	return p, nil
}

func scan(dir string) (rpc.StoreFingerprint, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return rpc.StoreFingerprint{}, err
	}
	pkg, ok := pkgs["store"]
	if !ok {
		return rpc.StoreFingerprint{}, fmt.Errorf("no package store in %s", dir)
	}
	files := make([]*ast.File, 0, len(pkg.Files))
	for _, name := range slices.Sorted(maps.Keys(pkg.Files)) {
		files = append(files, pkg.Files[name])
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Importer: emptyImports{}, Error: func(error) {}}
	checked, _ := conf.Check("store", fset, files, info)
	if checked == nil {
		return rpc.StoreFingerprint{}, errors.New("type-checking the store package failed")
	}
	gen, ok := checked.Scope().Lookup("storeVersion").(*types.Const)
	if !ok {
		return rpc.StoreFingerprint{}, errors.New("no const storeVersion")
	}
	generation, ok := constant.Int64Val(gen.Val())
	if !ok {
		return rpc.StoreFingerprint{}, fmt.Errorf("storeVersion is %s, not an integer", gen.Val())
	}
	out := rpc.StoreFingerprint{Generation: int(generation), Channels: map[string]int{}}
	schemas := varLiteral(files, "channelSchemas")
	if schemas == nil {
		return rpc.StoreFingerprint{}, errors.New("no composite literal var channelSchemas")
	}
	for _, elt := range schemas.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return rpc.StoreFingerprint{}, errors.New("channelSchemas: an element without a key")
		}
		key := info.Types[kv.Key].Value
		if key == nil || key.Kind() != constant.String {
			return rpc.StoreFingerprint{}, fmt.Errorf("channelSchemas: key %s is not a string constant", fset.Position(kv.Key.Pos()))
		}
		v, err := schemaVersion(info, kv.Value)
		if err != nil {
			return rpc.StoreFingerprint{}, fmt.Errorf("channelSchemas[%s]: %w", key, err)
		}
		out.Channels[constant.StringVal(key)] = v
	}
	if repairs := varLiteral(files, "storeRepairs"); repairs != nil {
		for _, elt := range repairs.Elts {
			v := info.Types[elt].Value
			if v == nil || v.Kind() != constant.String {
				return rpc.StoreFingerprint{}, fmt.Errorf("storeRepairs: %s is not a string constant", fset.Position(elt.Pos()))
			}
			out.Repairs = append(out.Repairs, constant.StringVal(v))
		}
		slices.Sort(out.Repairs)
	}
	return out, nil
}

func schemaVersion(info *types.Info, e ast.Expr) (int, error) {
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return 0, errors.New("not a composite literal")
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "version" {
			v := info.Types[kv.Value].Value
			if v == nil || v.Kind() != constant.Int {
				return 0, errors.New("version is not an integer constant")
			}
			n, _ := constant.Int64Val(v)
			return int(n), nil
		}
	}
	return 0, errors.New("no version field")
}

func varLiteral(files []*ast.File, name string) *ast.CompositeLit {
	for _, f := range files {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if id.Name != name || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.CompositeLit); ok {
						return lit
					}
				}
			}
		}
	}
	return nil
}

func load(path string) (*golden, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &g, nil
}

func save(path string, g golden) error {
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func git(root string, out *bytes.Buffer, args ...string) error {
	c := exec.Command("git", append([]string{"-C", root}, args...)...)
	if out != nil {
		c.Stdout = out
	}
	return c.Run()
}
