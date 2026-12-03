package store

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func TestDeletingAGrantedRoleFormEndsItsHoldersBoxSession(t *testing.T) {
	b := NewTestBackend(t)
	var mu sync.Mutex
	var told []string
	b.Feed(TopologyFeed{Grants: func(ids []string) {
		mu.Lock()
		told = append(told, ids...)
		mu.Unlock()
	}})
	holder, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"holder"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	target, _ := json.Marshal(holder)
	grants, _ := json.Marshal([]form.PathGrant{{Path: "/srv/seat", Mode: "ro", Until: time.Now().Add(time.Hour)}})
	role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": target, form.PathGrantsKey: grants}, nil))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	told = nil
	mu.Unlock()
	if err := b.Remove(role, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(told, holder) {
		t.Fatalf("deleting the role told %v, not its holder %s", told, holder)
	}
}
