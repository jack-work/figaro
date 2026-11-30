package store

import (
	"slices"
	"testing"
)

func TestChangedSinceNamesWhatMovedAndNothingWhenIdle(t *testing.T) {
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	a, _, err := b.ForkWith("", 0, patchSet(map[string]string{"mantra": "a"}))
	if err != nil {
		t.Fatal(err)
	}
	held, _, err := b.ForkWith("", 0, patchSet(map[string]string{"mantra": "held"}))
	if err != nil {
		t.Fatal(err)
	}
	seq := b.ChangeSeq()
	expect := func(what string, want ...string) {
		t.Helper()
		ids, now := b.ChangedSince(seq)
		for _, id := range want {
			if !slices.Contains(ids, id) {
				t.Errorf("%s: ChangedSince names %v, missing %s", what, ids, id)
			}
		}
		if len(want) == 0 && len(ids) > 0 {
			t.Errorf("%s: ChangedSince names %v, want nothing", what, ids)
		}
		seq = now
	}

	expect("idle")
	if err := b.UpdateMeta(a, func(m *AriaMeta) { m.Mantra = "moved" }); err != nil {
		t.Fatal(err)
	}
	expect("a meta write", a)
	if _, err := b.ApplyForm(a, patchSet(map[string]string{"mantra": "again"})); err != nil {
		t.Fatal(err)
	}
	expect("a form write", a)
	child, _, err := b.ForkWith(a, 0, patchSet(map[string]string{"mantra": "child"}))
	if err != nil {
		t.Fatal(err)
	}
	expect("a fork", child)
	role, _, err := b.CreateForm("", patchSet(map[string]string{"name": "Boss", "target-aria": held}))
	if err != nil {
		t.Fatal(err)
	}
	expect("a role pointed at a figaro", role, held)
	if _, err := b.ApplyForm(role, patchSet(map[string]string{"target-aria": a})); err != nil {
		t.Fatal(err)
	}
	expect("a role moved to another figaro", role, held, a)
	b.bury([]string{child})
	expect("a burial", child)
	expect("idle again")
}
