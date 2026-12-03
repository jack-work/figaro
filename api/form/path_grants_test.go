package form

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAPathGrantListRefusesEntriesTheValetCouldNotFence(t *testing.T) {
	until := `"2026-12-04T00:00:00Z"`
	bad := map[string]string{
		"relative path": `[{"path":"srv/x","mode":"ro","until":` + until + `}]`,
		"unclean path":  `[{"path":"/srv/../etc","mode":"ro","until":` + until + `}]`,
		"unknown mode":  `[{"path":"/srv/x","mode":"rwx","until":` + until + `}]`,
		"no until":      `[{"path":"/srv/x","mode":"ro"}]`,
		"not a list":    `{"path":"/srv/x"}`,
		"null":          `null`,
	}
	for name, raw := range bad {
		if err := ShapePathGrants().Check(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: %s accepted", name, raw)
		}
	}
	if err := ShapePathGrants().Check(json.RawMessage(`[{"path":"/srv/x","mode":"rw","until":` + until + `,"node":"merlin"}]`)); err != nil {
		t.Fatal(err)
	}
	if w := WriterOf(PathGrantsKey); w != WriterOwner {
		t.Fatalf("%s is written by %s, not the owner", PathGrantsKey, w)
	}
}

func TestOnlyUnexpiredGrantsForThisNodeAreLive(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	gs := []PathGrant{
		{Path: "/a", Mode: "ro", Until: now.Add(time.Hour)},
		{Path: "/b", Mode: "ro", Until: now},
		{Path: "/c", Mode: "ro", Until: now.Add(time.Hour), Node: "spain"},
		{Path: "/d", Mode: "ro", Until: now.Add(time.Hour), Node: "merlin"},
	}
	live := LivePathGrants(gs, "merlin", now)
	if len(live) != 2 || live[0].Path != "/a" || live[1].Path != "/d" {
		t.Fatalf("live %+v", live)
	}
	if len(gs) != 4 {
		t.Fatal("LivePathGrants changed its argument")
	}
}
