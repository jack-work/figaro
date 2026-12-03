package valet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
)

func TestTheValetChecksEveryFormGrantItselfAndEndsTheSessionAtTheEarliestUntil(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "work")
	data := t.TempDir()
	for _, d := range []string{work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	v := Valet{Home: home, MaxGrant: 24 * time.Hour, Host: "merlin"}
	asked := []sandbox.Grant{
		{Path: work, Write: true, Until: now.Add(2 * time.Hour)},
		{Path: data, Until: now.Add(time.Hour)},
		{Path: data, Until: now},
		{Path: data, Until: now.Add(48 * time.Hour)},
		{Path: home, Until: now.Add(time.Hour)},
		{Path: "/", Until: now.Add(time.Hour)},
		{Path: data, Until: now.Add(time.Hour), Node: "spain"},
		{Path: data, Until: now.Add(30 * time.Minute), Node: "merlin"},
		{Path: filepath.Join(data, "missing"), Until: now.Add(time.Hour)},
	}
	a := v.Admit("abcdef0123456789", asked, now)
	if len(a.Grants) != 3 {
		t.Fatalf("admitted %+v, refused %v", a.Grants, a.Refused)
	}
	if !a.Grants[0].Write() || a.Grants[1].Write() {
		t.Fatalf("modes %+v", a.Grants)
	}
	for _, g := range a.Grants {
		if g.Figaro != "abcdef0123456789" {
			t.Fatalf("grant names %q", g.Figaro)
		}
	}
	if !a.Until.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("session ends %s, want the earliest until", a.Until)
	}
	for _, want := range []string{"expired", "longest grant", "home directory", "granted on spain", "no such file"} {
		found := false
		for _, r := range a.Refused {
			found = found || strings.Contains(r, want)
		}
		if !found {
			t.Errorf("no refusal says %q: %v", want, a.Refused)
		}
	}
}
