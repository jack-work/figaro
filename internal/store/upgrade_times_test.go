package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

type nodeTimes struct {
	lastActive, lastAccess, reapsAt int64
}

func timesOf(t *testing.T, b *XwalBackend, ids []string) map[string]nodeTimes {
	t.Helper()
	out := map[string]nodeTimes{}
	for _, id := range ids {
		meta, err := b.Meta(id)
		if err != nil {
			t.Fatal(err)
		}
		at := nodeTimes{lastActive: b.LastTS(id), lastAccess: b.LastAccess(id)}
		if e, ok := ttlEntryOf(id, meta); ok {
			at.reapsAt = e.ReapsAt(48*time.Hour, at.lastActive)
		}
		out[id] = at
	}
	return out
}

func TestTheUpgradeKeepsEveryNodesTimes(t *testing.T) {
	dir := t.TempDir()
	var quiet string
	fx := buildLegacyStore(t, dir, func(b *XwalBackend, fx legacyFixture) {
		quiet = newWatchers(t, b, 1)[0]
		turn(t, b, quiet, 2)
		lives := setPatch(map[string]string{"system.ttl": "24h"})
		for _, id := range []string{quiet, fx.aria} {
			if _, err := b.ApplyForm(id, lives); err != nil {
				t.Fatal(err)
			}
		}
		listed := map[string]json.RawMessage{form.StudiesKey: json.RawMessage(`["` + fx.live[0] + `"]`)}
		if _, err := b.ApplyFormPrivileged(fx.aria, form.Build(form.Snapshot{}, listed, nil)); err != nil {
			t.Fatal(err)
		}
	})
	schema, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	schema.LibrettosOut, schema.Inherited, schema.StoreVersion = false, false, runtimeNamesGeneration
	schema.Applied = []string{quotaMirrorName, "grants-moved"}
	if err := writeSchema(dir, schema); err != nil {
		t.Fatal(err)
	}
	ids := append([]string{fx.aria, quiet}, fx.live...)

	before := filepath.Join(t.TempDir(), "store")
	copyTree(t, dir, before)
	old, err := openXwalBackend(before, legacySegment, false)
	if err != nil {
		t.Fatal(err)
	}
	want := timesOf(t, old, ids)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	role := map[string]string{fx.aria: "studier", quiet: "quiet figaro"}
	for _, id := range fx.live {
		role[id] = "studied form"
	}
	for _, id := range ids {
		if want[id].lastActive == 0 || role[id] != "studied form" && want[id].reapsAt == 0 {
			t.Fatalf("%s %s starts with no times to keep: %+v", role[id], id, want[id])
		}
	}
	time.Sleep(50 * time.Millisecond)

	copied := filepath.Join(t.TempDir(), "store")
	copyTree(t, dir, copied)
	if _, err := MigrateCopy(copied, dir, CopyOptions{SegmentSize: legacySegment}); err != nil {
		t.Fatal(err)
	}
	b, err := NewXwalBackend(copied, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	got := timesOf(t, b, ids)
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("%s %s: after the upgrade %+v, before it %+v", role[id], id, got[id], want[id])
		}
	}

	wrote := time.Now().UnixMilli()
	if _, err := b.ApplyForm(fx.aria, setPatch(map[string]string{"note": "after"})); err != nil {
		t.Fatal(err)
	}
	if ts := b.store.LastTS(fx.aria); ts < wrote {
		t.Fatalf("a write after the upgrade carries %d, written at %d", ts, wrote)
	}
}
