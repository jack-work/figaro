package store

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func TestADeletedRoleStopsBeingARole(t *testing.T) {
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	holder := newWatchers(t, b, 1)[0]
	raw, _ := json.Marshal(holder)
	role, _, err := b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{targetAriaKey: raw, nameKey: json.RawMessage(`"zz-seat"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.StudyForm(holder, role, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(role, false); err != nil {
		t.Fatal(err)
	}
	if snap, err := b.FormState(role); err == nil {
		if v := snap.Lookup(targetAriaKey); v != nil {
			t.Errorf("FormState of the deleted role still answers target-aria %s", *v)
		}
	}
	if since, err := b.FormSince(role, 0); err == nil {
		t.Errorf("a deleted form still reads by id at version %d", since.Version)
	}
	if slices.ContainsFunc(b.Forms(), func(n NodeView) bool { return n.ID == role }) {
		t.Error("Forms() lists the deleted role")
	}
	if got, _ := b.ScanRoleForms(); got[role] != "" {
		t.Errorf("ScanRoleForms finds the deleted role pointing at %s", got[role])
	}
	if held := b.RolesHeldBy(holder); slices.Contains(held, role) {
		t.Errorf("the holder still holds the deleted role: %v", held)
	}
	s, err := b.Studied(role)
	if err != nil {
		t.Fatalf("the holder's study of the deleted role is gone: %v", err)
	}
	if _, ok := s.State().Get(targetAriaKey); ok {
		t.Error("the husk still names a holder")
	}
	b.Close()
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	again.SeedRoles(context.Background(), 0)
	if got, _ := again.RoleForms(); got[role] != "" {
		t.Errorf("after a restart the role index holds the deleted role -> %s", got[role])
	}
	if roles, forms, _ := again.FormsNamed("zz-seat"); slices.Contains(roles, role) || slices.Contains(forms, role) {
		t.Errorf("after a restart the name zz-seat resolves to the deleted role (roles %v forms %v)", roles, forms)
	}
}

func TestAHuskIsHiddenFromEveryPublicReader(t *testing.T) {
	be, src, _, _ := studiedUnboundForm(t)
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.FormAt(src); err == nil {
		t.Error("FormAt reads a husk")
	}
	if _, err := be.FormVersion(src); err == nil {
		t.Error("FormVersion reads a husk")
	}
	if _, err := be.FormStateAt(src, 1); err == nil {
		t.Error("FormStateAt reads a husk")
	}
	if _, err := be.FormPatchesBetween(src, 0, 1); err == nil {
		t.Error("FormPatchesBetween reads a husk")
	}
	if _, err := be.FormLog(src, FormLogQuery{}); err == nil {
		t.Error("FormLog reads a husk")
	}
	if slices.Contains(be.ConversationIDs(), src) || slices.ContainsFunc(be.Forms(), func(n NodeView) bool { return n.ID == src }) {
		t.Error("a husk is listed")
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("its studier lost it: %v", err)
	}
}

func TestARecursiveDeleteHusksOnlyWhatAStudierNeeds(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	parent, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "parent"}))
	if err != nil {
		t.Fatal(err)
	}
	studied, _, err := be.CreateForm(parent, setPatch(map[string]string{"brief": "studied child"}))
	if err != nil {
		t.Fatal(err)
	}
	sibling, _, err := be.CreateForm(parent, setPatch(map[string]string{"brief": "unstudied child"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, studied, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(parent, true); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(studied); err != nil {
		t.Fatalf("the studied child lost its husk: %v", err)
	}
	if _, ok := be.store.trunks.Kind(sibling); ok {
		t.Error("an unstudied child outside any studier's lineage was kept as a husk")
	}
	if meta, _ := readJSON[AriaMeta](be.metaPath(studied)); meta == nil || !meta.Husk {
		t.Error("the studied child is not marked a husk")
	}
}
