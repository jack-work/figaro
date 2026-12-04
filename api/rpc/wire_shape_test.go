package rpc

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

var updateWire = flag.Bool("update-wire", false, "record new wire fields in the golden for the current protocol")

type wireShape map[string][]string

func currentWireShape(t *testing.T) wireShape {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	structs := map[string]*ast.StructType{}
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.TYPE {
					continue
				}
				for _, sp := range gd.Specs {
					ts := sp.(*ast.TypeSpec)
					if st, ok := ts.Type.(*ast.StructType); ok && ts.Name.IsExported() {
						structs[ts.Name.Name] = st
					}
				}
			}
		}
	}
	if len(structs) == 0 {
		t.Fatal("found no struct types in api/rpc: the guard checks nothing")
	}
	out := wireShape{}
	var fields func(name string, st *ast.StructType, into map[string]bool)
	fields = func(name string, st *ast.StructType, into map[string]bool) {
		for _, f := range st.Fields.List {
			tag := ""
			if f.Tag != nil {
				tag = reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("json")
			}
			jname := strings.Split(tag, ",")[0]
			if jname == "-" {
				continue
			}
			if len(f.Names) == 0 {
				if id, ok := f.Type.(*ast.Ident); ok && jname == "" {
					if inner, ok := structs[id.Name]; ok {
						fields(id.Name, inner, into)
					}
				}
				continue
			}
			for _, n := range f.Names {
				if !n.IsExported() {
					continue
				}
				if jname != "" {
					into[jname] = true
				} else {
					into[n.Name] = true
				}
			}
		}
	}
	for name, st := range structs {
		set := map[string]bool{}
		fields(name, st, set)
		for _, legacy := range WireLegacyNames[name] {
			set[legacy] = true
		}
		var names []string
		for n := range set {
			names = append(names, n)
		}
		sort.Strings(names)
		out[name] = names
	}
	return out
}

func wireGoldenPath() string {
	return filepath.Join("testdata", "wire_shape", fmt.Sprintf("protocol-%d.json", ProtocolVersion))
}

func diffShape(golden, now wireShape) (removed, added []string) {
	for typ, names := range golden {
		cur := map[string]bool{}
		for _, n := range now[typ] {
			cur[n] = true
		}
		if now[typ] == nil {
			removed = append(removed, typ+" (the whole type)")
			continue
		}
		for _, n := range names {
			if !cur[n] {
				removed = append(removed, typ+"."+n)
			}
		}
	}
	for typ, names := range now {
		old := map[string]bool{}
		for _, n := range golden[typ] {
			old[n] = true
		}
		for _, n := range names {
			if !old[n] {
				added = append(added, typ+"."+n)
			}
		}
	}
	sort.Strings(removed)
	sort.Strings(added)
	return
}

// Within one protocol a wire field may be added but never removed or renamed:
// the JSON names of every exported api/rpc struct are recorded per protocol, and
// a name that disappears fails unless it is declared in WireLegacyNames (a
// compat path that still reads and writes it) or ProtocolVersion is bumped,
// which starts a new golden.
func TestTheWireLosesNoFieldWithinAProtocol(t *testing.T) {
	now := currentWireShape(t)
	path := wireGoldenPath()
	var golden wireShape
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &golden); err != nil {
			t.Fatal(err)
		}
	} else if !*updateWire {
		t.Fatalf("no wire golden for protocol %d at %s: a protocol bump starts a new one; "+
			"record it with go test ./api/rpc -run TestTheWireLosesNoFieldWithinAProtocol -update-wire", ProtocolVersion, path)
	}
	removed, added := diffShape(golden, now)
	if len(removed) > 0 {
		t.Fatalf("protocol %d wire lost fields: %s\n"+
			"A rename or removal needs a compat path that still reads and writes the old name "+
			"(declare it in WireLegacyNames) or a ProtocolVersion bump; see skills/figaro/reference/compatibility.md.",
			ProtocolVersion, strings.Join(removed, ", "))
	}
	if *updateWire {
		merged := wireShape{}
		for typ, names := range golden {
			merged[typ] = names
		}
		for typ, names := range now {
			set := map[string]bool{}
			for _, n := range merged[typ] {
				set[n] = true
			}
			for _, n := range names {
				set[n] = true
			}
			var all []string
			for n := range set {
				all = append(all, n)
			}
			sort.Strings(all)
			merged[typ] = all
		}
		b, err := json.MarshalIndent(merged, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if len(added) > 0 {
		t.Fatalf("protocol %d wire gained fields the golden does not record: %s\n"+
			"record them with go test ./api/rpc -run TestTheWireLosesNoFieldWithinAProtocol -update-wire",
			ProtocolVersion, strings.Join(added, ", "))
	}
}
