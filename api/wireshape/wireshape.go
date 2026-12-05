package wireshape

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type Shape struct {
	Version  string                       `json:"version"`
	Protocol int                          `json:"protocol"`
	Types    map[string]map[string]string `json:"types"`
	Custom   []string                     `json:"custom"`
	Consts   map[string]string            `json:"consts"`
}

type Delta struct {
	Lost    []string
	Changed []string
	Added   []string
}

func (d Delta) Breaks() bool { return len(d.Lost)+len(d.Changed) > 0 }

func (d Delta) String() string {
	var b strings.Builder
	if len(d.Lost) > 0 {
		fmt.Fprintf(&b, "  lost: %s\n", strings.Join(d.Lost, ", "))
	}
	if len(d.Changed) > 0 {
		fmt.Fprintf(&b, "  changed: %s\n", strings.Join(d.Changed, "; "))
	}
	return b.String()
}

var customMarshalMethods = map[string]bool{
	"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true, "UnmarshalText": true,
}

func Scan(dir string) (Shape, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return Shape{}, err
	}
	structs := map[string]*ast.StructType{}
	custom := []string{}
	consts := map[string]string{}
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.GenDecl:
					switch d.Tok {
					case token.CONST:
						collectConsts(d, consts)
					case token.TYPE:
						for _, sp := range d.Specs {
							ts := sp.(*ast.TypeSpec)
							if st, ok := ts.Type.(*ast.StructType); ok && ts.Name.IsExported() {
								structs[ts.Name.Name] = st
							}
						}
					}
				case *ast.FuncDecl:
					if d.Recv == nil || !customMarshalMethods[d.Name.Name] || len(d.Recv.List) == 0 {
						continue
					}
					recv := types.ExprString(d.Recv.List[0].Type)
					custom = append(custom, strings.TrimPrefix(recv, "*")+"."+d.Name.Name)
				}
			}
		}
	}
	if len(structs) == 0 {
		return Shape{}, fmt.Errorf("found no struct types in %s: the guard checks nothing", dir)
	}
	sort.Strings(custom)
	out := Shape{Types: map[string]map[string]string{}, Custom: custom, Consts: consts}
	for name, st := range structs {
		fields := map[string]string{}
		if err := collectFields(name, st, structs, fields); err != nil {
			return Shape{}, err
		}
		out.Types[name] = fields
	}
	return out, nil
}

func collectConsts(d *ast.GenDecl, into map[string]string) {
	for _, sp := range d.Specs {
		vs := sp.(*ast.ValueSpec)
		kind := ""
		if vs.Type != nil {
			kind = types.ExprString(vs.Type)
		}
		for i, n := range vs.Names {
			if !n.IsExported() || i >= len(vs.Values) {
				continue
			}
			if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				into[n.Name] = kind + "|" + lit.Value
			}
		}
	}
}

func collectFields(owner string, st *ast.StructType, structs map[string]*ast.StructType, into map[string]string) error {
	for _, f := range st.Fields.List {
		tag := ""
		if f.Tag != nil {
			tag = reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("json")
		}
		jname, opts, _ := strings.Cut(tag, ",")
		if jname == "-" && opts == "" {
			continue
		}
		if len(f.Names) == 0 {
			id, ok := f.Type.(*ast.Ident)
			if !ok {
				return fmt.Errorf("%s embeds %s, which the wire guard does not analyse (only a bare local struct is inlined); teach the guard before adding it", owner, types.ExprString(f.Type))
			}
			inner, ok := structs[id.Name]
			if !ok || jname != "" {
				return fmt.Errorf("%s embeds %s (a non-struct or a tagged embed), which the wire guard does not analyse; teach the guard before adding it", owner, id.Name)
			}
			if err := collectFields(owner, inner, structs, into); err != nil {
				return err
			}
			continue
		}
		for _, n := range f.Names {
			if !n.IsExported() {
				continue
			}
			name := jname
			if name == "" {
				name = n.Name
			}
			into[name] = types.ExprString(f.Type) + "|" + opts
		}
	}
	return nil
}

func Diff(golden, now Shape) Delta {
	var d Delta
	for typ, fields := range golden.Types {
		cur, ok := now.Types[typ]
		if !ok {
			d.Lost = append(d.Lost, typ+" (the whole type)")
			continue
		}
		for n, kind := range fields {
			switch got, ok := cur[n]; {
			case !ok:
				d.Lost = append(d.Lost, typ+"."+n)
			case got != kind:
				d.Changed = append(d.Changed, fmt.Sprintf("%s.%s: %s -> %s", typ, n, kind, got))
			}
		}
	}
	for typ, fields := range now.Types {
		for n := range fields {
			if _, ok := golden.Types[typ][n]; !ok {
				d.Added = append(d.Added, typ+"."+n)
			}
		}
	}
	for n, v := range golden.Consts {
		switch got, ok := now.Consts[n]; {
		case !ok:
			d.Lost = append(d.Lost, "const "+n)
		case got != v:
			d.Changed = append(d.Changed, fmt.Sprintf("const %s: %s -> %s", n, v, got))
		}
	}
	for n := range now.Consts {
		if _, ok := golden.Consts[n]; !ok {
			d.Added = append(d.Added, "const "+n)
		}
	}
	had, has := set(golden.Custom), set(now.Custom)
	for c := range has {
		if !had[c] {
			d.Changed = append(d.Changed, "custom marshaller added: "+c)
		}
	}
	for c := range had {
		if !has[c] {
			d.Changed = append(d.Changed, "custom marshaller removed: "+c)
		}
	}
	sort.Strings(d.Lost)
	sort.Strings(d.Changed)
	sort.Strings(d.Added)
	return d
}

func set(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func Check(golden, now Shape) error {
	if golden.Protocol != now.Protocol {
		return nil
	}
	if d := Diff(golden, now); d.Breaks() {
		return fmt.Errorf("the wire lost or changed fields since %s, still at protocol %d:\n%s"+
			"A rename, removal or type or encoding change of a wire field is a protocol change: bump rpc.ProtocolVersion; "+
			"see skills/figaro/reference/compatibility.md", golden.Version, golden.Protocol, d)
	}
	return nil
}

func Cut(golden *Shape, now Shape, version string) (Shape, error) {
	out := now
	out.Version = version
	if golden == nil {
		return out, nil
	}
	cut, err := cutBetween(golden.Version, version)
	if err != nil {
		return Shape{}, err
	}
	if err := Check(*golden, now); err != nil {
		return Shape{}, err
	}
	if now.Protocol != golden.Protocol && cut == "patch" {
		return Shape{}, fmt.Errorf("%s is a patch over a wire break: %s spoke protocol %d and this tree speaks %d. "+
			"A break of wire, store, config or CLI is a minor", version, golden.Version, golden.Protocol, now.Protocol)
	}
	return out, nil
}

func cutBetween(from, to string) (string, error) {
	a, err := semver(from)
	if err != nil {
		return "", err
	}
	b, err := semver(to)
	if err != nil {
		return "", err
	}
	switch {
	case b[0] > a[0]:
		return "major", nil
	case b[0] == a[0] && b[1] > a[1]:
		return "minor", nil
	case b[0] == a[0] && b[1] == a[1] && b[2] > a[2]:
		return "patch", nil
	}
	return "", fmt.Errorf("%s is not newer than %s, which recorded the wire golden", to, from)
}

func semver(v string) ([3]int, error) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("version %q is not X.Y.Z", v)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, fmt.Errorf("version %q is not X.Y.Z", v)
		}
		out[i] = n
	}
	return out, nil
}

func Load(path string) (*Shape, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s Shape
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

func Save(path string, s Shape) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
