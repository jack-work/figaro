package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func setQueueState(t *testing.T, b *XwalBackend, id, entry, state string, aria string) {
	t.Helper()
	at, err := b.FormAt(id)
	if err != nil {
		t.Fatal(err)
	}
	snap := at.Snapshot
	raw, _ := json.Marshal(state)
	set := map[string]json.RawMessage{"queue." + entry + ".state": raw}
	if _, err := b.ApplyFormWrite(id, FormWrite{Patch: form.Build(snap, set, nil), Origin: Origin{Principal: "user:1000", Aria: aria}}); err != nil {
		t.Fatal(err)
	}
}

func TestTheFormLogReadsAStateSeriesThroughToTheSweep(t *testing.T) {
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	const aria = "0123456789abcdef0123456789abcdef"
	role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"name": json.RawMessage(`"Engineer"`), "target-aria": json.RawMessage(`"` + aria + `"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	id := newBoardForm(t, b)
	setHistoryShort(t, b, id)
	start := time.Now()
	setQueueState(t, b, id, "x", "posted", "")
	setQueueState(t, b, id, "y", "posted", "")
	setQueueState(t, b, id, "x", "claimed", aria)
	setQueueState(t, b, id, "x", "done", aria)
	head, _ := b.FormAt(id)
	old, _ := json.Marshal("2020-01-01T00:00:00Z")
	if _, err := b.ApplyFormPrivileged(id, form.Build(head.Snapshot, map[string]json.RawMessage{"queue.x.state_at": old}, nil)); err != nil {
		t.Fatal(err)
	}
	if n, err := b.SweepQueueEntries(time.Now(), time.Hour); err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}

	page, err := b.FormLog(id, FormLogQuery{Keys: []string{"queue.x.state"}})
	if err != nil {
		t.Fatal(err)
	}
	type step struct{ old, new, by string }
	var got []step
	for _, r := range page.Records {
		es := r.Patch.Entries()
		if len(es) != 1 || es[0].Key != "queue.x.state" {
			t.Fatalf("v%d entries %+v", r.Version, es)
		}
		if r.At.Before(start.Add(-time.Second)) {
			t.Fatalf("v%d at %v, before the test began", r.Version, r.At)
		}
		got = append(got, step{string(es[0].Old), string(es[0].New), r.Origin.Principal})
		if r.Origin.Aria == aria && (len(r.Roles) != 1 || r.Roles[0] != (RoleRef{ID: role, Name: "Engineer"})) {
			t.Fatalf("v%d roles %+v", r.Version, r.Roles)
		}
	}
	want := []step{
		{"", `"posted"`, "user:1000"},
		{`"posted"`, `"claimed"`, "user:1000"},
		{`"claimed"`, `"done"`, "user:1000"},
		{`"done"`, "", "system:queue-sweep"},
	}
	if len(got) != len(want) {
		t.Fatalf("series %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("step %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if page.Head == 0 || page.Floor != 1 || page.More {
		t.Fatalf("page head %d floor %d more %v", page.Head, page.Floor, page.More)
	}
}

func TestTheFormLogPagesAndTails(t *testing.T) {
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		setQueueState(t, b, id, "x", s, "")
	}
	all, err := b.FormLog(id, FormLogQuery{Keys: []string{"queue.*.state"}})
	if err != nil || len(all.Records) != 5 {
		t.Fatalf("%d records, %v", len(all.Records), err)
	}
	first, _ := b.FormLog(id, FormLogQuery{Keys: []string{"queue.*.state"}, Limit: 2})
	if len(first.Records) != 2 || !first.More || first.Records[0].Version != all.Records[0].Version {
		t.Fatalf("first page %+v", first)
	}
	next, _ := b.FormLog(id, FormLogQuery{Keys: []string{"queue.*.state"}, Limit: 2, After: first.Records[1].Version})
	if len(next.Records) != 2 || next.Records[0].Version != all.Records[2].Version {
		t.Fatalf("second page %+v", next)
	}
	tail, _ := b.FormLog(id, FormLogQuery{Keys: []string{"queue.*.state"}, Limit: 2, Tail: true})
	if len(tail.Records) != 2 || !tail.More || tail.Records[1].Version != all.Records[4].Version {
		t.Fatalf("tail %+v", tail)
	}
	future, _ := b.FormLog(id, FormLogQuery{Since: time.Now().Add(time.Hour)})
	if len(future.Records) != 0 {
		t.Fatalf("since the future: %d records", len(future.Records))
	}
}
