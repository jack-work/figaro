package form

import (
	"encoding/json"
	"testing"
)

func migrationSnap(kv map[string]string) Snapshot {
	set := map[string]json.RawMessage{}
	for k, v := range kv {
		set[k] = json.RawMessage(v)
	}
	return Snapshot{}.Apply(Build(Snapshot{}, set, nil))
}

func migratedAt(s Snapshot, k string) string {
	raw, ok := s.Get(k)
	if !ok {
		return ""
	}
	return string(raw)
}

func TestMoveKeyMovesAndLeavesAConflictAlone(t *testing.T) {
	s := migrationSnap(map[string]string{"a.old": `1`})
	p, note := MoveKey("a.old", "a.new")(s)
	got := s.Apply(p)
	if note != "" || migratedAt(got, "a.new") != "1" || migratedAt(got, "a.old") != "" {
		t.Fatalf("moved: %q new=%s old=%s", note, migratedAt(got, "a.new"), migratedAt(got, "a.old"))
	}
	s = migrationSnap(map[string]string{"a.old": `1`, "a.new": `2`})
	p, note = MoveKey("a.old", "a.new")(s)
	if !p.IsIdentity() || note == "" {
		t.Fatalf("a conflict was rewritten or not named: %q", note)
	}
}

func TestListToSetTurnsAListIntoKeyedEntriesOnce(t *testing.T) {
	s := migrationSnap(map[string]string{"r.s": `["@a","@b"]`})
	tr := ListToSet("r.s", "r.s", json.RawMessage("true"))
	p, note := tr(s)
	got := s.Apply(p)
	if note != "" || migratedAt(got, "r.s.@a") != "true" || migratedAt(got, "r.s.@b") != "true" {
		t.Fatalf("set: %q %s", note, migratedAt(got, "r.s"))
	}
	if p2, note := tr(got); !p2.IsIdentity() || note != "" {
		t.Fatalf("a second run changed the set or complained: %q", note)
	}
	if p3, note := tr(migrationSnap(map[string]string{"r.s": `7`})); !p3.IsIdentity() || note == "" {
		t.Fatalf("an unknown shape was rewritten or not named: %q", note)
	}
}

func TestChainFeedsEachTransformTheLastOnesResult(t *testing.T) {
	s := migrationSnap(map[string]string{"x": `["@a"]`})
	p, _ := Chain(MoveKey("x", "y"), ListToSet("y", "y", json.RawMessage("true")))(s)
	got := s.Apply(p)
	if migratedAt(got, "y.@a") != "true" || migratedAt(got, "x") != "" {
		t.Fatalf("chained: %s / %s", migratedAt(got, "y"), migratedAt(got, "x"))
	}
}
