package store_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

// kill -r of a parent keeps a studied child as a husk and unlinks the figaro
// the child's history runs through, drawn beside it. Whatever is stored under
// that figaro and drawn elsewhere takes its history along first: the husk, and
// a second child that goes in the same delete. Nothing is left alive and sealed.
func TestAHuskStoredUnderAnUnlinkedSiblingKeepsItsHistory(t *testing.T) {
	b, outfit := ttlPresentBackend(t)
	b.SetDetachCarry(carryNothing)
	parent, sibling, studier := parentAndSibling(t, b, outfit)
	var beneath []string
	for range 3 {
		_, id, err := b.Fork(sibling)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Arrange(map[string]string{id: parent}, nil, nil); err != nil {
			t.Fatal(err)
		}
		beneath = append(beneath, id)
	}
	studied := beneath[1]
	if _, err := b.StudyForm(studier, studied, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(parent, true); err != nil {
		t.Fatalf("kill -r: %v", err)
	}
	for _, id := range []string{sibling, beneath[0], beneath[2]} {
		if _, here := b.Node(id); here {
			t.Fatalf("%s, which nobody studies, is still here", id)
		}
	}
	for _, id := range []string{parent, studied} {
		if !b.IsHusk(id) {
			t.Fatalf("%s is not a husk", id)
		}
	}
	b.EvictIdle(nil, 0)
	snap, err := b.Studied(studied)
	if err != nil {
		t.Fatalf("the studier cannot read the husk: %v", err)
	}
	if v := snap.State().Lookup("said"); v == nil || *v != "before the fork" {
		t.Fatal("the husk lost what it inherited from the unlinked sibling")
	}
}

// A narrowing that cannot be carried to a survivor refuses the delete before
// its first seal.
func TestADeleteWhoseCarryFailsLeavesNothingSealed(t *testing.T) {
	b, outfit := ttlPresentBackend(t)
	b.SetDetachCarry(func([]string) error { return errors.New("no carry") })
	parent, sibling, _ := parentAndSibling(t, b, outfit)
	survivor, err := b.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Arrange(map[string]string{sibling: survivor}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(parent, true); err == nil {
		t.Fatal("the delete went through without its carry")
	}
	for _, id := range []string{parent, sibling} {
		if _, err := b.ApplyForm(id, patchOf("written", "after")); err != nil {
			t.Fatalf("%s lives and takes no write: %v", id, err)
		}
		if _, _, err := b.Fork(id); err != nil {
			t.Fatalf("%s lives and does not fork: %v", id, err)
		}
	}
}

func parentAndSibling(t *testing.T, b *store.XwalBackend, outfit string) (parent, sibling, studier string) {
	t.Helper()
	var err error
	if parent, err = b.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	if studier, err = b.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	withTurns(t, b, parent, 2)
	if _, sibling, err = b.Fork(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyForm(sibling, patchOf("said", "before the fork")); err != nil {
		t.Fatal(err)
	}
	return parent, sibling, studier
}

func patchOf(key, value string) form.Patch {
	return form.Build(form.Snapshot{}, map[string]json.RawMessage{key: json.RawMessage(`"` + value + `"`)}, nil)
}
