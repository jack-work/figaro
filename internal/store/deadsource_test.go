package store

import "testing"

// A drop on a deleted form is legal: the subscription goes and the bound form
// stops naming it. A real `fig kill` unlinks the source, so the libretto's
// source cannot be opened at all.
func TestDropAfterTheSourceIsUnlinked(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	outfit, err := be.CreateOutfit("gone", setPatch(map[string]string{"system.model": "m"}))
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(sourceID, setPatch(map[string]string{"brief": "doomed"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(watcher, sourceID, nil); err != nil {
		t.Fatal(err)
	}
	// The form is DELETED, not merely tombstoned: files unlinked, node gone.
	if err := be.Remove(sourceID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(watcher, sourceID); err != nil {
		t.Fatalf("dropping a study of a DELETED form was refused: %v", err)
	}
	studies, err := be.StudiedBy(watcher)
	if err != nil {
		t.Fatal(err)
	}
	if len(studies) != 0 {
		t.Fatalf("the bound form still names a deleted form: %v", studies)
	}
}

// And the study path must not wedge either: an aria that studies a form
// which is then deleted, and is then FORKED, must still fork.
func TestForkWithADeadStudiedForm(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	outfit, err := be.CreateOutfit("gonefork", setPatch(map[string]string{"system.model": "m"}))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(parent, sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(sourceID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := be.Fork(parent); err != nil {
		t.Fatalf("forking an aria that studies a deleted form failed: %v", err)
	}
}

// The real case: the daemon restarts between the deletion and the drop, so
// the libretto must be reachable without its source.
func TestDropAfterTheSourceIsUnlinkedAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	outfit, err := be.CreateOutfit("restart", setPatch(map[string]string{"system.model": "m"}))
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	sourceID, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(watcher, sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(sourceID, false); err != nil {
		t.Fatal(err)
	}
	be.Close()

	// A fresh daemon over the same store.
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()

	if _, err := again.DropForm(watcher, sourceID); err != nil {
		t.Fatalf("after a restart, dropping a study of a deleted form was refused: %v", err)
	}
	studies, err := again.StudiedBy(watcher)
	if err != nil {
		t.Fatal(err)
	}
	if len(studies) != 0 {
		t.Fatalf("the bound form still names a deleted form after the drop: %v", studies)
	}
}
