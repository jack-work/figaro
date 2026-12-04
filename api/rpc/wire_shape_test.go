package rpc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var updateWire = flag.Bool("update-wire", false, "record new wire fields in the golden for the current protocol")

type wireModel struct {
	Types  map[string]map[string]string `json:"types"`
	Custom []string                     `json:"custom"`
	Consts map[string]string            `json:"consts"`
}

var customMarshalMethods = map[string]bool{
	"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true, "UnmarshalText": true,
}

func scanWire(dir string) (wireModel, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return wireModel{}, err
	}
	structs := map[string]*ast.StructType{}
	var custom []string
	consts := map[string]string{}
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.GenDecl:
					if d.Tok == token.CONST {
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
									consts[n.Name] = kind + "|" + lit.Value
								}
							}
						}
						continue
					}
					if d.Tok != token.TYPE {
						continue
					}
					for _, sp := range d.Specs {
						ts := sp.(*ast.TypeSpec)
						if st, ok := ts.Type.(*ast.StructType); ok && ts.Name.IsExported() {
							structs[ts.Name.Name] = st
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
		return wireModel{}, errors.New("found no struct types in api/rpc: the guard checks nothing")
	}
	sort.Strings(custom)
	out := wireModel{Types: map[string]map[string]string{}, Custom: custom, Consts: consts}
	if out.Custom == nil {
		out.Custom = []string{}
	}
	var collect func(owner string, st *ast.StructType, into map[string]string) error
	collect = func(owner string, st *ast.StructType, into map[string]string) error {
		for _, f := range st.Fields.List {
			tag := ""
			if f.Tag != nil {
				tag = reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("json")
			}
			parts := strings.Split(tag, ",")
			jname, opts := parts[0], strings.Join(parts[1:], ",")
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
				if err := collect(owner, inner, into); err != nil {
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
	for name, st := range structs {
		fields := map[string]string{}
		if err := collect(name, st, fields); err != nil {
			return wireModel{}, err
		}
		out.Types[name] = fields
	}
	return out, nil
}

func diffWire(golden, now wireModel) (removed, changed, added []string) {
	for typ, fields := range golden.Types {
		cur, ok := now.Types[typ]
		if !ok {
			removed = append(removed, typ+" (the whole type)")
			continue
		}
		for n, kind := range fields {
			switch got, ok := cur[n]; {
			case !ok:
				removed = append(removed, typ+"."+n)
			case got != kind:
				changed = append(changed, fmt.Sprintf("%s.%s: %s -> %s", typ, n, kind, got))
			}
		}
	}
	for typ, fields := range now.Types {
		for n := range fields {
			if _, ok := golden.Types[typ][n]; !ok {
				added = append(added, typ+"."+n)
			}
		}
	}
	for n, v := range golden.Consts {
		switch got, ok := now.Consts[n]; {
		case !ok:
			removed = append(removed, "const "+n)
		case got != v:
			changed = append(changed, fmt.Sprintf("const %s: %s -> %s", n, v, got))
		}
	}
	for n := range now.Consts {
		if _, ok := golden.Consts[n]; !ok {
			added = append(added, "const "+n)
		}
	}
	have := map[string]bool{}
	for _, c := range golden.Custom {
		have[c] = true
	}
	cur := map[string]bool{}
	for _, c := range now.Custom {
		cur[c] = true
		if !have[c] {
			added = append(added, "custom "+c)
		}
	}
	for _, c := range golden.Custom {
		if !cur[c] {
			removed = append(removed, "custom "+c)
		}
	}
	sort.Strings(removed)
	sort.Strings(changed)
	sort.Strings(added)
	return
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mergeWire(golden, now wireModel) wireModel {
	out := wireModel{Types: map[string]map[string]string{}, Custom: append([]string{}, golden.Custom...), Consts: map[string]string{}}
	for n, v := range golden.Consts {
		out.Consts[n] = v
	}
	for n, v := range now.Consts {
		out.Consts[n] = v
	}
	for typ, fields := range golden.Types {
		out.Types[typ] = map[string]string{}
		for n, k := range fields {
			out.Types[typ][n] = k
		}
	}
	for typ, fields := range now.Types {
		if out.Types[typ] == nil {
			out.Types[typ] = map[string]string{}
		}
		for n, k := range fields {
			out.Types[typ][n] = k
		}
	}
	seen := map[string]bool{}
	for _, c := range out.Custom {
		seen[c] = true
	}
	for _, c := range now.Custom {
		if !seen[c] {
			out.Custom = append(out.Custom, c)
		}
	}
	sort.Strings(out.Custom)
	return out
}

type wireCheck struct {
	protocol   int
	goldenPath string
	digests    map[int]string
	update     bool
}

// checkWire is the guard. It returns the digest to record when an update
// succeeded, and an error when the wire lost, changed or gained anything the
// golden does not allow.
func checkWire(c wireCheck, now wireModel) (string, error) {
	recorded := c.digests[c.protocol]
	raw, err := os.ReadFile(c.goldenPath)
	var golden wireModel
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &golden); err != nil {
			return "", err
		}
		if got := digestOf(raw); recorded == "" && !c.update {
			return "", fmt.Errorf("protocol %d has a golden but no digest in WireShapeDigests (api/rpc/door.go)", c.protocol)
		} else if recorded != "" && got != recorded {
			return "", fmt.Errorf("the wire golden %s changed without its digest: it is %s and api/rpc/door.go records %s for protocol %d.\n"+
				"The golden may only grow, and only through -update-wire; restore it from git, or bump ProtocolVersion for a new protocol", c.goldenPath, got, recorded, c.protocol)
		}
	case errors.Is(err, os.ErrNotExist):
		if recorded != "" {
			return "", fmt.Errorf("the wire golden %s is missing but api/rpc/door.go records its digest for protocol %d: "+
				"restore it from git. Regenerating it would forget what the protocol promised; a new wire needs a ProtocolVersion bump", c.goldenPath, c.protocol)
		}
		if !c.update {
			return "", fmt.Errorf("no wire golden for protocol %d at %s: a protocol bump starts a new one; record it with go test ./api/rpc -run TestTheWireLosesNoFieldWithinAProtocol -update-wire", c.protocol, c.goldenPath)
		}
		golden = wireModel{Types: map[string]map[string]string{}, Custom: []string{}}
	default:
		return "", err
	}
	removed, changed, added := diffWire(golden, now)
	if len(removed)+len(changed) > 0 {
		return "", fmt.Errorf("protocol %d wire lost or changed fields:\n  lost: %s\n  changed: %s\n"+
			"A rename, removal or type or encoding change of a wire field is a protocol change: bump rpc.ProtocolVersion "+
			"(in a minor release); see skills/figaro/reference/compatibility.md.",
			c.protocol, strings.Join(removed, ", "), strings.Join(changed, "; "))
	}
	if len(added) > 0 && !c.update {
		return "", fmt.Errorf("protocol %d wire gained entries the golden does not record: %s\n"+
			"record them with go test ./api/rpc -run TestTheWireLosesNoFieldWithinAProtocol -update-wire",
			c.protocol, strings.Join(added, ", "))
	}
	if !c.update {
		return "", nil
	}
	merged := mergeWire(golden, now)
	b, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(c.goldenPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(c.goldenPath, b, 0o644); err != nil {
		return "", err
	}
	return digestOf(b), nil
}

var digestLine = regexp.MustCompile(`(?m)^\t(\d+): "sha256:[0-9a-f]+",\n`)

func recordDigest(doorPath string, protocol int, digest string) error {
	src, err := os.ReadFile(doorPath)
	if err != nil {
		return err
	}
	line := fmt.Sprintf("\t%d: %q,\n", protocol, digest)
	s := string(src)
	replaced := false
	s = digestLine.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, fmt.Sprintf("\t%d:", protocol)) {
			replaced = true
			return line
		}
		return m
	})
	if !replaced {
		marker := "var WireShapeDigests = map[int]string{\n"
		i := strings.Index(s, marker)
		if i < 0 {
			return errors.New("WireShapeDigests not found in " + doorPath)
		}
		s = s[:i+len(marker)] + line + s[i+len(marker):]
	}
	return os.WriteFile(doorPath, []byte(s), 0o644)
}

// Within one protocol a wire field may be added but never removed, renamed or
// retyped: every exported api/rpc struct's JSON names, field kinds and
// encoding options, and the types with a custom marshaller, are recorded per
// protocol, and the golden's digest sits beside ProtocolVersion so a deleted
// and regenerated golden shows up as a diff next to the version. Anything
// else fails, and the only remedy is a ProtocolVersion bump.
func TestTheWireLosesNoFieldWithinAProtocol(t *testing.T) {
	now, err := scanWire(".")
	if err != nil {
		t.Fatal(err)
	}
	c := wireCheck{
		protocol:   ProtocolVersion,
		goldenPath: filepath.Join("testdata", "wire_shape", fmt.Sprintf("protocol-%d.json", ProtocolVersion)),
		digests:    WireShapeDigests,
		update:     *updateWire,
	}
	digest, err := checkWire(c, now)
	if err != nil {
		t.Fatal(err)
	}
	if *updateWire {
		if err := recordDigest("door.go", ProtocolVersion, digest); err != nil {
			t.Fatal(err)
		}
	}
}

func writeGolden(t *testing.T, dir string, m wireModel) (string, string) {
	t.Helper()
	b, _ := json.MarshalIndent(m, "", "  ")
	b = append(b, '\n')
	p := filepath.Join(dir, "protocol-1.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, digestOf(b)
}

func baseModel() wireModel {
	return wireModel{
		Types:  map[string]map[string]string{"T": {"a": "string|", "n": "uint64|omitempty"}},
		Custom: []string{},
		Consts: map[string]string{"CapQuaImages": "Capability|\"qua.images\""},
	}
}

func TestADeletedGoldenCannotBeRegeneratedWithoutABump(t *testing.T) {
	dir := t.TempDir()
	path, digest := writeGolden(t, dir, baseModel())
	renamed := wireModel{Types: map[string]map[string]string{"T": {"act": "string|", "n": "uint64|omitempty"}}, Custom: []string{}, Consts: map[string]string{}}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}, update: true}, renamed)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("rm plus -update-wire rewrote the golden for a renamed field: %v", err)
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("the golden was rewritten")
	}
}

func TestAnEditedGoldenNeedsItsDigestBesideTheVersion(t *testing.T) {
	dir := t.TempDir()
	path, digest := writeGolden(t, dir, baseModel())
	edited := baseModel()
	delete(edited.Types["T"], "a")
	writeGolden(t, dir, edited)
	if _, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}}, edited); err == nil ||
		!strings.Contains(err.Error(), "without its digest") {
		t.Fatalf("a hand-edited golden passed: %v", err)
	}
}

func TestAChangedKindOrOptionOrCustomMarshallerFailsTheGuard(t *testing.T) {
	cases := map[string]func(m *wireModel){
		"uint64 to string":       func(m *wireModel) { m.Types["T"]["n"] = "string|omitempty" },
		"omitempty dropped":      func(m *wireModel) { m.Types["T"]["n"] = "uint64|" },
		"string option added":    func(m *wireModel) { m.Types["T"]["n"] = "uint64|omitempty,string" },
		"custom marshaller gone": func(m *wireModel) { m.Custom = nil },
		"constant value changed": func(m *wireModel) { m.Consts["CapQuaImages"] = "Capability|\"qua.pictures\"" },
		"constant removed":       func(m *wireModel) { delete(m.Consts, "CapQuaImages") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			g := baseModel()
			g.Custom = []string{"T.MarshalJSON"}
			path, digest := writeGolden(t, dir, g)
			now := baseModel()
			now.Custom = []string{"T.MarshalJSON"}
			mutate(&now)
			if _, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}}, now); err == nil {
				t.Fatalf("%s passed the guard", name)
			}
		})
	}
	dir := t.TempDir()
	path, digest := writeGolden(t, dir, baseModel())
	now := baseModel()
	now.Custom = []string{"T.MarshalJSON"}
	if _, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}}, now); err == nil ||
		!strings.Contains(err.Error(), "custom T.MarshalJSON") {
		t.Fatalf("a new custom marshaller passed without being recorded: %v", err)
	}
}

func TestAnAdditionIsRecordedByTheUpdateAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	path, digest := writeGolden(t, dir, baseModel())
	now := baseModel()
	now.Types["T"]["b"] = "bool|omitempty"
	if _, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}}, now); err == nil {
		t.Fatal("an unrecorded addition passed without -update-wire")
	}
	got, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: digest}, update: true}, now)
	if err != nil || got == digest || got == "" {
		t.Fatalf("update = %q, %v: want a new digest", got, err)
	}
	if _, err := checkWire(wireCheck{protocol: 1, goldenPath: path, digests: map[int]string{1: got}}, now); err != nil {
		t.Fatalf("the recorded addition fails afterwards: %v", err)
	}
}

func TestAnEmbeddedTypeTheGuardCannotReadFailsLoudly(t *testing.T) {
	for name, src := range map[string]string{
		"pointer":   "package p\ntype Base struct{ A string `json:\"a\"` }\ntype T struct{ *Base }\n",
		"qualified": "package p\nimport \"time\"\ntype T struct{ time.Time }\n",
		"generic":   "package p\ntype G[X any] struct{ V X }\ntype T struct{ G[int] }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := scanWire(dir); err == nil || !strings.Contains(err.Error(), "does not analyse") {
				t.Fatalf("scan accepted an embedded %s type silently: %v", name, err)
			}
		})
	}
}

func TestEveryRecordedProtocolKeepsItsGolden(t *testing.T) {
	if len(WireShapeDigests) == 0 {
		t.Fatal("no digests recorded: the guard checks nothing")
	}
	for protocol, want := range WireShapeDigests {
		path := filepath.Join("testdata", "wire_shape", fmt.Sprintf("protocol-%d.json", protocol))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("protocol %d is recorded but its golden is gone: %v", protocol, err)
		}
		if got := digestOf(raw); got != want {
			t.Fatalf("protocol %d golden is %s, door.go records %s: an old protocol's golden is history and does not change", protocol, got, want)
		}
	}
	if _, ok := WireShapeDigests[ProtocolVersion]; !ok {
		t.Fatalf("ProtocolVersion %d has no digest: a bump starts a new golden (-update-wire)", ProtocolVersion)
	}
}

func TestABumpStartsANewGoldenAndLeavesTheOldOneAlone(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldDigest := writeGolden(t, dir, baseModel())
	renamed := wireModel{Types: map[string]map[string]string{"T": {"act": "string|", "n": "uint64|omitempty"}}, Custom: []string{}, Consts: map[string]string{}}
	newPath := filepath.Join(dir, "protocol-2.json")
	c := wireCheck{protocol: 2, goldenPath: newPath, digests: map[int]string{1: oldDigest}}
	if _, err := checkWire(c, renamed); err == nil {
		t.Fatal("a bumped protocol with no golden passed without being recorded")
	}
	c.update = true
	digest, err := checkWire(c, renamed)
	if err != nil || digest == "" {
		t.Fatalf("recording the new protocol: %q, %v", digest, err)
	}
	if got, _ := os.ReadFile(oldPath); digestOf(got) != oldDigest {
		t.Fatal("recording protocol 2 changed the protocol 1 golden")
	}
}
