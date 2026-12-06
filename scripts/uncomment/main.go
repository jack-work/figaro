package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type counts struct {
	files, changed, removed, kept int
}

func main() {
	root := flag.String("root", ".", "module root to walk")
	exclude := flag.String("exclude", "", "file of slash paths relative to root to leave untouched")
	write := flag.Bool("w", false, "rewrite files in place")
	list := flag.Bool("l", false, "print the paths that would change")
	flag.Parse()

	skip, err := readExclusions(*exclude)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var c counts
	err = filepath.WalkDir(*root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(*root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && skippedDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || skip[rel] {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, removed, kept, err := Purge(rel, src)
		if errors.Is(err, errGenerated) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		c.files++
		c.kept += kept
		if bytes.Equal(out, src) {
			return nil
		}
		c.changed++
		c.removed += removed
		if *list {
			fmt.Println(rel)
		}
		if *write {
			return os.WriteFile(path, out, d.Type().Perm()|0o644)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "files %d, changed %d, comment lines removed %d, comment groups kept %d\n", c.files, c.changed, c.removed, c.kept)
}

func skippedDir(name string) bool {
	return name == "testdata" || name == "vendor" || name == "third_party" || strings.HasPrefix(name, ".")
}

func readExclusions(path string) (map[string]bool, error) {
	skip := map[string]bool{}
	if path == "" {
		return skip, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			skip[strings.TrimPrefix(line, "./")] = true
		}
	}
	return skip, sc.Err()
}

var errGenerated = errors.New("generated file")

var generated = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)

func Purge(rel string, src []byte) ([]byte, int, int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, 0, 0, err
	}
	if ast.IsGenerated(file) || generated.Match(src) {
		return src, 0, 0, errGenerated
	}
	keep := keptGroups(rel, file)
	tf := fset.File(file.Pos())
	type span struct{ from, to int }
	var cuts []span
	removed, kept := 0, 0
	for _, g := range file.Comments {
		if keep[g] {
			kept++
			continue
		}
		for _, c := range g.List {
			if isDirective(c.Text) {
				continue
			}
			from, to := tf.Offset(c.Pos()), tf.Offset(c.End())
			removed += strings.Count(c.Text, "\n") + 1
			ls := lineStart(src, from)
			le := lineEnd(src, to)
			if blank(src[ls:from]) && blank(src[to:le]) {
				if le < len(src) {
					le++
				}
				cuts = append(cuts, span{ls, le})
				continue
			}
			if blank(src[to:le]) {
				for from > ls && (src[from-1] == ' ' || src[from-1] == '\t') {
					from--
				}
			}
			cuts = append(cuts, span{from, to})
		}
	}
	if len(cuts) == 0 {
		return src, 0, kept, nil
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i].from < cuts[j].from })
	var b bytes.Buffer
	at := 0
	for _, s := range cuts {
		if s.from < at {
			s.from = at
		}
		b.Write(src[at:s.from])
		at = s.to
	}
	b.Write(src[at:])
	out, err := format.Source(b.Bytes())
	if err != nil {
		return nil, 0, 0, fmt.Errorf("format after purge: %w", err)
	}
	if err := sameTokens(src, out); err != nil {
		return nil, 0, 0, err
	}
	return out, removed, kept, nil
}

func keptGroups(rel string, file *ast.File) map[*ast.CommentGroup]bool {
	keep := map[*ast.CommentGroup]bool{}
	if file.Doc != nil && isLicense(file.Doc) {
		keep[file.Doc] = true
	}
	for _, g := range file.Comments {
		if g.End() >= file.Package {
			break
		}
		if isLicense(g) {
			keep[g] = true
		}
	}
	for _, imp := range file.Imports {
		if imp.Path.Value == `"C"` {
			for _, d := range file.Decls {
				if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT && gd.Pos() <= imp.Pos() && imp.End() <= gd.End() {
					keepGroup(keep, gd.Doc)
				}
			}
			keepGroup(keep, imp.Doc)
		}
	}
	if !godocPackage(rel) {
		return keep
	}
	keepGroup(keep, file.Doc)
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() && exportedReceiver(d) {
				keepGroup(keep, d.Doc)
			}
		case *ast.GenDecl:
			any := false
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						any = true
						keepGroup(keep, s.Doc)
						keepGroup(keep, s.Comment)
						keepFields(keep, s.Type)
					}
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.IsExported() {
							any = true
							keepGroup(keep, s.Doc)
							keepGroup(keep, s.Comment)
						}
					}
				}
			}
			if any {
				keepGroup(keep, d.Doc)
			}
		}
	}
	return keep
}

func keepFields(keep map[*ast.CommentGroup]bool, t ast.Expr) {
	var fl *ast.FieldList
	switch t := t.(type) {
	case *ast.StructType:
		fl = t.Fields
	case *ast.InterfaceType:
		fl = t.Methods
	default:
		return
	}
	for _, f := range fl.List {
		exported := len(f.Names) == 0
		for _, n := range f.Names {
			exported = exported || n.IsExported()
		}
		if exported {
			keepGroup(keep, f.Doc)
			keepGroup(keep, f.Comment)
		}
	}
}

func keepGroup(keep map[*ast.CommentGroup]bool, g *ast.CommentGroup) {
	if g != nil {
		keep[g] = true
	}
}

func exportedReceiver(d *ast.FuncDecl) bool {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return true
	}
	t := d.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.IsExported()
		default:
			return false
		}
	}
}

func godocPackage(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) < 2 || (parts[0] != "api" && parts[0] != "sdk") {
		return false
	}
	for _, p := range parts[:len(parts)-1] {
		if p == "internal" {
			return false
		}
	}
	return true
}

func isLicense(g *ast.CommentGroup) bool {
	t := g.Text()
	return strings.Contains(t, "Copyright") || strings.Contains(t, "SPDX-License-Identifier")
}

var directive = regexp.MustCompile(`^//([a-z0-9]+:[a-z0-9]|line |extern |export |nolint| \+build)`)

func isDirective(text string) bool {
	return directive.MatchString(text)
}

func lineStart(src []byte, i int) int {
	for i > 0 && src[i-1] != '\n' {
		i--
	}
	return i
}

func lineEnd(src []byte, i int) int {
	for i < len(src) && src[i] != '\n' {
		i++
	}
	return i
}

func blank(b []byte) bool {
	return len(bytes.TrimSpace(b)) == 0
}

type tok struct {
	t   token.Token
	lit string
}

func tokens(src []byte) ([]tok, error) {
	fset := token.NewFileSet()
	f := fset.AddFile("", -1, len(src))
	var s scanner.Scanner
	var errs scanner.ErrorList
	s.Init(f, src, func(pos token.Position, msg string) { errs.Add(pos, msg) }, scanner.ScanComments)
	var out []tok
	for {
		_, t, lit := s.Scan()
		if t == token.EOF {
			break
		}
		if t == token.COMMENT {
			if isDirective(lit) {
				out = append(out, tok{t, lit})
			}
			continue
		}
		if t == token.SEMICOLON {
			lit = ";"
		}
		out = append(out, tok{t, lit})
	}
	return out, errs.Err()
}

func sameTokens(a, b []byte) error {
	ta, err := tokens(a)
	if err != nil {
		return err
	}
	tb, err := tokens(b)
	if err != nil {
		return err
	}
	if len(ta) != len(tb) {
		return fmt.Errorf("purge changed the token stream: %d tokens became %d", len(ta), len(tb))
	}
	for i := range ta {
		if ta[i] != tb[i] {
			return fmt.Errorf("purge changed token %d: %v %q became %v %q", i, ta[i].t, ta[i].lit, tb[i].t, tb[i].lit)
		}
	}
	return nil
}
