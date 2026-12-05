package wireshape

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const wireSrc = "package p\n\n" +
	"type Capability string\n\n" +
	"const CapQuaImages Capability = \"qua.images\"\n\n" +
	"type ViewAction struct {\n" +
	"\tAction string `json:\"action\"`\n" +
	"\tN      uint64 `json:\"n,omitempty\"`\n" +
	"}\n"

func scanSrc(t *testing.T, src string, protocol int) Shape {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Protocol = protocol
	return s
}

func released(t *testing.T, version string, protocol int) Shape {
	t.Helper()
	g, err := Cut(nil, scanSrc(t, wireSrc, protocol), version)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestABreakWithinTheReleasedProtocolFails(t *testing.T) {
	golden := released(t, "0.102.0", 1)
	for name, src := range map[string]string{
		"rename":            strings.Replace(wireSrc, "json:\"action\"", "json:\"key\"", 1),
		"removal":           strings.Replace(wireSrc, "\tN      uint64 `json:\"n,omitempty\"`\n", "", 1),
		"kind change":       strings.Replace(wireSrc, "N      uint64", "N      string", 1),
		"dropped omitempty": strings.Replace(wireSrc, `n,omitempty`, `n`, 1),
		"string option":     strings.Replace(wireSrc, `n,omitempty`, `n,omitempty,string`, 1),
		"constant value":    strings.Replace(wireSrc, `"qua.images"`, `"qua.pictures"`, 1),
		"custom marshaller": wireSrc + "func (ViewAction) MarshalJSON() ([]byte, error) { return nil, nil }\n",
	} {
		t.Run(name, func(t *testing.T) {
			if src == wireSrc {
				t.Fatal("the mutation did not apply")
			}
			if err := Check(golden, scanSrc(t, src, 1)); err == nil {
				t.Fatalf("%s passed the guard at the released protocol", name)
			}
		})
	}
}

func TestAnAdditionPassesTheGuard(t *testing.T) {
	golden := released(t, "0.102.0", 1)
	grown := strings.Replace(wireSrc, "\tN      uint64", "\tB      bool `json:\"b,omitempty\"`\n\tN      uint64", 1)
	if err := Check(golden, scanSrc(t, grown, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestAReleaseOverABumpRecordsTheNewShapeAndGuardsIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "release.json")
	if err := Save(path, released(t, "0.102.0", 1)); err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(wireSrc, "json:\"action\"", "json:\"act\"", 1)
	golden, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(*golden, scanSrc(t, renamed, 1)); err == nil {
		t.Fatal("the rename passed without a bump")
	}
	if _, err := Cut(golden, scanSrc(t, renamed, 1), "0.103.0"); err == nil {
		t.Fatal("a release recorded a break at the released protocol")
	}
	bumped := scanSrc(t, renamed, 2)
	next, err := Cut(golden, bumped, "0.103.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(path, next); err != nil {
		t.Fatal(err)
	}
	golden, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if golden.Version != "0.103.0" || golden.Protocol != 2 {
		t.Fatalf("golden is %s at protocol %d, want 0.103.0 at 2", golden.Version, golden.Protocol)
	}
	if err := Check(*golden, bumped); err != nil {
		t.Fatalf("the shape the release recorded fails its own guard: %v", err)
	}
	removed := strings.Replace(renamed, "\tN      uint64 `json:\"n,omitempty\"`\n", "", 1)
	if err := Check(*golden, scanSrc(t, removed, 2)); err == nil {
		t.Fatal("a removal after the release passed at protocol 2")
	}
}

func TestAPatchOverAWireBreakIsRefused(t *testing.T) {
	golden := released(t, "0.102.0", 1)
	renamed := scanSrc(t, strings.Replace(wireSrc, "json:\"action\"", "json:\"act\"", 1), 2)
	if _, err := Cut(&golden, renamed, "0.102.1"); err == nil || !strings.Contains(err.Error(), "patch over a wire break") {
		t.Fatalf("a patch cut over protocol 1 to 2: %v", err)
	}
	if _, err := Cut(&golden, renamed, "0.103.0"); err != nil {
		t.Fatalf("a minor cut over the bump: %v", err)
	}
	grown := scanSrc(t, strings.Replace(wireSrc, "\tN      uint64", "\tB      bool `json:\"b,omitempty\"`\n\tN      uint64", 1), 1)
	if _, err := Cut(&golden, grown, "0.102.1"); err != nil {
		t.Fatalf("a patch that only adds a field: %v", err)
	}
}

func TestACutMustMoveTheVersionForward(t *testing.T) {
	golden := released(t, "0.102.0", 1)
	same := scanSrc(t, wireSrc, 1)
	for _, v := range []string{"0.102.0", "0.101.9", "0.99.0", "0.102", "x.y.z"} {
		if _, err := Cut(&golden, same, v); err == nil {
			t.Fatalf("a cut to %s over 0.102.0 was recorded", v)
		}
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
			if _, err := Scan(dir); err == nil || !strings.Contains(err.Error(), "does not analyse") {
				t.Fatalf("scan accepted an embedded %s type silently: %v", name, err)
			}
		})
	}
}
