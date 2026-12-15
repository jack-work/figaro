package rpc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const protocol1File = "protocol1.go"

// The previous protocol's names may be spelled in api/rpc only in
// protocol1.go, so deleting that file in 0.105.0 deletes them all.
func TestThePreviousProtocolsNamesLiveInOneFile(t *testing.T) {
	retired := map[string]bool{protocol1LapseMethod: true, protocol1AddressField: true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == protocol1File {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			name, _, _ := strings.Cut(reflect.StructTag(s).Get("json"), ",")
			for _, cand := range []string{s, name} {
				if retired[cand] {
					t.Errorf("%s: %q is a name of the previous protocol; it belongs in %s", fset.Position(lit.Pos()), cand, protocol1File)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no file checked")
	}
}
