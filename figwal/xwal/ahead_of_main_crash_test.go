package xwal

import (
	"os"
	"testing"
)

func TestADurableRecordAheadOfMainSurvivesACrash(t *testing.T) {
	if os.Getenv("XWAL_OPEN_ISSUES") == "" {
		t.Skip("#296: unclean-open repair trims a synced keyed record stamped one past main")
	}
	dir := t.TempDir()
	s, err := OpenStore(dir, schedOptions())
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Trunks.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(id, "main", 0, []byte(`"turn"`), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(id, schedNotes, 0, []byte("ahead"), nil); err != nil {
		t.Fatal(err)
	}
	x, err := s.Trunks.Head(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.syncAll(); err != nil {
		t.Fatal(err)
	}
	durable := x.DurableThrough(schedNotes)
	x.Close()
	if durable != 1 {
		t.Fatalf("the note is not durable: %d", durable)
	}
	if err := s.Abandon(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(dir, schedOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ReadAt(id, schedNotes, 1); err != nil {
		t.Fatalf("a record DurableThrough promised is gone after a crash: %v", err)
	}
}
