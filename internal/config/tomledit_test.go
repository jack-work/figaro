package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func editedFile(t *testing.T, src string, edits ...Edit) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if src != "" {
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&Loaded{}).EditTOMLFile(p, 0o600, edits...); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestASetKeepsCommentsAndOrder(t *testing.T) {
	src := "# mine\ndefault_outfit = \"old\" # was\n\n[cli]\n# echo\necho_prompt = true\n"
	got := editedFile(t, src, SetKey("new", "default_outfit"))
	want := "# mine\ndefault_outfit = \"new\"\n\n[cli]\n# echo\necho_prompt = true\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestASetOfAMissingKeyLandsInItsTableAfterItsLastKey(t *testing.T) {
	src := "[authz]\nowner = \"me\"\n\n[cli]\necho_prompt = true\n"
	got := editedFile(t, src, SetKey("policy.toml", "authz", "policy"))
	want := "[authz]\nowner = \"me\"\npolicy = \"policy.toml\"\n\n[cli]\necho_prompt = true\n"
	if got != want {
		t.Fatalf("got\n%s", got)
	}
}

func TestASetOfAMissingTableAppendsIt(t *testing.T) {
	got := editedFile(t, "# keep\nx = 1", SetKey("alice", "authz", "peercred", "uids", "1001"))
	want := "# keep\nx = 1\n\n[authz.peercred.uids]\n1001 = \"alice\"\n"
	if got != want {
		t.Fatalf("got\n%q", got)
	}
}

func TestATableDeleteTakesItsSubtablesAndNothingElse(t *testing.T) {
	src := "# top\n[troupe]\nname = \"t\"\n[troupe.x]\na = 1\n[cli]\n# c\necho_prompt = true\n"
	got := editedFile(t, src, DeleteTable("troupe"))
	want := "# top\n[cli]\n# c\necho_prompt = true\n"
	if got != want {
		t.Fatalf("got\n%s", got)
	}
}

func TestAKeyDeleteLeavesItsNeighbours(t *testing.T) {
	src := "[endpoint.tls]\nlisten = \"a\"\nadvertise = \"b\" # x\n"
	got := editedFile(t, src, DeleteKey("endpoint", "tls", "advertise"))
	if got != "[endpoint.tls]\nlisten = \"a\"\n" {
		t.Fatalf("got\n%s", got)
	}
}

func TestAMultiLineArrayIsOneKey(t *testing.T) {
	src := "[angelus]\npath = [\n  \"/a\",\n  \"/b\",\n]\n# after\n"
	got := editedFile(t, src, SetKey([]string{"/c"}, "angelus", "path"))
	if got != "[angelus]\npath = [\"/c\"]\n# after\n" {
		t.Fatalf("got\n%s", got)
	}
}

func TestAShapeTheLineEditCannotFollowStillGetsTheRightValues(t *testing.T) {
	src := "cli.echo_prompt = true\ndefault_outfit = \"old\"\n"
	got := editedFile(t, src, SetKey("new", "default_outfit"))
	if !strings.Contains(got, `default_outfit = "new"`) || !strings.Contains(got, "echo_prompt = true") {
		t.Fatalf("got\n%s", got)
	}
}

func TestAnEditOfAMissingFileCreatesIt(t *testing.T) {
	if got := editedFile(t, "", SetKey("x", "default_outfit")); got != "default_outfit = \"x\"\n" {
		t.Fatalf("got %q", got)
	}
}
